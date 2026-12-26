#include "native.h"
#include <curl/curl.h>
#include <arpa/inet.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>
static pthread_once_t curl_global_once = PTHREAD_ONCE_INIT;
static void init_curl_global(void) { curl_global_init(CURL_GLOBAL_DEFAULT); }
struct zhttp { CURL *handle; CURLSH *share; };
struct response_buffer { char *data; size_t size,capacity,limit; };
static int is_always_blocked_ipv4(uint32_t ip) {
 return (ip>>24)==0||(ip>>16)==0xa9fe||ip==0x646464c8||(ip>>28)==0xe||(ip>>28)==0xf;
}
static int blocked_ipv4(uint32_t ip,int block_loopback) {
 return is_always_blocked_ipv4(ip)||(block_loopback&&(ip>>24)==127);
}
static int is_nat64_prefix(const struct in6_addr *ip) {
 static const unsigned char well_known[12]={0x00,0x64,0xff,0x9b,0,0,0,0,0,0,0,0};
 static const unsigned char local_use[6]={0x00,0x64,0xff,0x9b,0x00,0x01};
 return !memcmp(ip->s6_addr,well_known,sizeof(well_known))||!memcmp(ip->s6_addr,local_use,sizeof(local_use));
}
static curl_socket_t policy_socket(void *user,curlsocktype purpose,struct curl_sockaddr *address) {
 (void)purpose;
 int block_loopback=user?*(const int*)user:1;
 if(address->family==AF_INET&&address->addrlen>=sizeof(struct sockaddr_in)){
  struct sockaddr_in addr;memcpy(&addr,&address->addr,sizeof(addr));
  if(blocked_ipv4(ntohl(addr.sin_addr.s_addr),block_loopback))return CURL_SOCKET_BAD;
 }else if(address->family==AF_INET6&&address->addrlen>=sizeof(struct sockaddr_in6)){
  struct sockaddr_in6 addr;memcpy(&addr,&address->addr,sizeof(addr));
  const struct in6_addr *ip=&addr.sin6_addr;
  if(IN6_IS_ADDR_UNSPECIFIED(ip)||IN6_IS_ADDR_LINKLOCAL(ip)||IN6_IS_ADDR_MULTICAST(ip)||IN6_IS_ADDR_V4COMPAT(ip))return CURL_SOCKET_BAD;
  if(block_loopback&&IN6_IS_ADDR_LOOPBACK(ip))return CURL_SOCKET_BAD;
  if(IN6_IS_ADDR_V4MAPPED(ip)||is_nat64_prefix(ip)){
   uint32_t mapped;memcpy(&mapped,&ip->s6_addr[12],sizeof(mapped));
   if(blocked_ipv4(ntohl(mapped),block_loopback))return CURL_SOCKET_BAD;
  }
  struct in6_addr metadata;
  if(inet_pton(AF_INET6,"fd00:ec2::254",&metadata)==1&&!memcmp(ip,&metadata,sizeof(metadata)))return CURL_SOCKET_BAD;
 }else return CURL_SOCKET_BAD;
 return socket(address->family,address->socktype,address->protocol);
}
static size_t receive_data(char *data,size_t size,size_t count,void *user) {
 struct response_buffer *buffer=user;
 if(size&&count>SIZE_MAX/size)return 0;
 size_t n=size*count;
 if(n>buffer->limit-buffer->size)return 0;
 size_t need=buffer->size+n+1;
 if(need>buffer->capacity){
  size_t capacity=buffer->capacity?buffer->capacity*2:4096;
  if(capacity<need)capacity=need;
  if(capacity>buffer->limit+1)capacity=buffer->limit+1;
  char *grown=realloc(buffer->data,capacity);if(!grown)return 0;
  buffer->data=grown;buffer->capacity=capacity;
 }
 memcpy(buffer->data+buffer->size,data,n);buffer->size+=n;buffer->data[buffer->size]=0;return n;
}
zhttp_share *zhttp_share_new(void) {
 pthread_once(&curl_global_once, init_curl_global);
 CURLSH *share=curl_share_init();
 if(!share)return NULL;
 if(curl_share_setopt(share,CURLSHOPT_SHARE,CURL_LOCK_DATA_CONNECT)!=CURLSHE_OK||
    curl_share_setopt(share,CURLSHOPT_SHARE,CURL_LOCK_DATA_SSL_SESSION)!=CURLSHE_OK||
    curl_share_setopt(share,CURLSHOPT_SHARE,CURL_LOCK_DATA_DNS)!=CURLSHE_OK){
  curl_share_cleanup(share);return NULL;
 }
 return (zhttp_share*)share;
}
void zhttp_share_free(zhttp_share *share) { if(share)curl_share_cleanup((CURLSH*)share); }
zhttp *zhttp_new(zhttp_share *share) {
 pthread_once(&curl_global_once, init_curl_global);
 zhttp *request=calloc(1,sizeof(*request));
 if(!request)return NULL;
 request->handle=curl_easy_init();
 if(!request->handle){free(request);return NULL;}
 request->share=(CURLSH*)share;
 return request;
}
void zhttp_free(zhttp *request) { if(!request)return;curl_easy_cleanup(request->handle);free(request); }
#define ZHTTP_SETOPT(c, opt, val) do { CURLcode _rc = curl_easy_setopt((c), (opt), (val)); if (_rc != CURLE_OK) { result = _rc; goto fail_opt; } } while (0)
char *zhttp_request(zhttp *request,const char *url,const char *method,const char *data,size_t size,int has_data,const char *headers,const char *proxy,int set_proxy,int restricted,long auth,const char *username,const char *password,long timeout_ms,long connect_timeout_ms,size_t *response_size,long *status,char **response_headers,char **error) {
 struct response_buffer body={.limit=32*1024*1024},head={.limit=128*1024};struct curl_slist *fields=NULL;char *copy=strdup(headers),*save=NULL;
 if(!copy){*error=strdup("cannot allocate HTTP headers");return NULL;}
 for(char *line=strtok_r(copy,"\n",&save);line;line=strtok_r(NULL,"\n",&save)){
  struct curl_slist *next=curl_slist_append(fields,line);
  if(!next){curl_slist_free_all(fields);free(copy);*error=strdup("cannot allocate HTTP headers");return NULL;}
  fields=next;
 }
 CURL *curl=request->handle;
 CURLcode result=CURLE_OK;
 curl_easy_reset(curl);
 ZHTTP_SETOPT(curl,CURLOPT_SHARE,request->share);
 ZHTTP_SETOPT(curl,CURLOPT_URL,url);
 if(strcmp(method,"HEAD")==0)ZHTTP_SETOPT(curl,CURLOPT_NOBODY,1L);
 else if(strcmp(method,"GET")!=0||has_data){
  if(has_data||strcmp(method,"POST")==0){
   ZHTTP_SETOPT(curl,CURLOPT_POSTFIELDS,size?data:"");
   ZHTTP_SETOPT(curl,CURLOPT_POSTFIELDSIZE_LARGE,(curl_off_t)size);
  }
  if(strcmp(method,"POST")!=0)ZHTTP_SETOPT(curl,CURLOPT_CUSTOMREQUEST,method);
 }
 int block_loopback=restricted?1:0;
 ZHTTP_SETOPT(curl,CURLOPT_HTTPHEADER,fields);ZHTTP_SETOPT(curl,CURLOPT_FOLLOWLOCATION,0L);ZHTTP_SETOPT(curl,CURLOPT_MAXREDIRS,0L);
 ZHTTP_SETOPT(curl,CURLOPT_PROTOCOLS_STR,"http,https");ZHTTP_SETOPT(curl,CURLOPT_REDIR_PROTOCOLS_STR,"http,https");
 ZHTTP_SETOPT(curl,CURLOPT_CONNECTTIMEOUT_MS,connect_timeout_ms);ZHTTP_SETOPT(curl,CURLOPT_TIMEOUT_MS,timeout_ms);ZHTTP_SETOPT(curl,CURLOPT_NOSIGNAL,1L);
 ZHTTP_SETOPT(curl,CURLOPT_ACCEPT_ENCODING,"");
 ZHTTP_SETOPT(curl,CURLOPT_OPENSOCKETFUNCTION,policy_socket);
 ZHTTP_SETOPT(curl,CURLOPT_OPENSOCKETDATA,&block_loopback);
 if(auth!=0){
  ZHTTP_SETOPT(curl,CURLOPT_HTTPAUTH,auth);
  ZHTTP_SETOPT(curl,CURLOPT_USERNAME,username);
  ZHTTP_SETOPT(curl,CURLOPT_PASSWORD,password);
 }
 if(restricted)ZHTTP_SETOPT(curl,CURLOPT_PROXY,"");
 else if(set_proxy)ZHTTP_SETOPT(curl,CURLOPT_PROXY,proxy);
 ZHTTP_SETOPT(curl,CURLOPT_WRITEFUNCTION,receive_data);ZHTTP_SETOPT(curl,CURLOPT_WRITEDATA,&body);ZHTTP_SETOPT(curl,CURLOPT_HEADERFUNCTION,receive_data);ZHTTP_SETOPT(curl,CURLOPT_HEADERDATA,&head);
 result=curl_easy_perform(curl);curl_easy_getinfo(curl,CURLINFO_RESPONSE_CODE,status);
 fail_opt:
 curl_easy_setopt(curl,CURLOPT_OPENSOCKETFUNCTION,NULL);curl_easy_setopt(curl,CURLOPT_OPENSOCKETDATA,NULL);
 curl_easy_setopt(curl,CURLOPT_HTTPHEADER,NULL);curl_easy_setopt(curl,CURLOPT_POSTFIELDS,NULL);curl_slist_free_all(fields);free(copy);
 if(result!=CURLE_OK){*error=strdup(curl_easy_strerror(result));free(body.data);free(head.data);return NULL;}
 if(!body.data)body.data=strdup("");
 if(!head.data)head.data=strdup("");
 if(!body.data||!head.data){
  free(body.data);free(head.data);*error=strdup("cannot allocate HTTP response");return NULL;
 }
 *response_size=body.size;*response_headers=head.data;return body.data;
}
