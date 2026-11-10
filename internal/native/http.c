#include "native.h"
#include <curl/curl.h>
#include <stdlib.h>
#include <string.h>
struct zhttp { CURL *handle; };
struct response_buffer { char *data; size_t size,limit; };
static size_t receive_data(char *data,size_t size,size_t count,void *user) {
 struct response_buffer *buffer=user;size_t n=size*count;
 if(n>buffer->limit-buffer->size)return 0;
 char *grown=realloc(buffer->data,buffer->size+n+1);if(!grown)return 0;
 buffer->data=grown;memcpy(buffer->data+buffer->size,data,n);buffer->size+=n;buffer->data[buffer->size]=0;return n;
}
zhttp *zhttp_new(void) { zhttp *request=calloc(1,sizeof(*request));if(!request)return NULL;request->handle=curl_easy_init();if(!request->handle){free(request);return NULL;}return request; }
void zhttp_free(zhttp *request) { if(!request)return;curl_easy_cleanup(request->handle);free(request); }
char *zhttp_request(zhttp *request,const char *url,const char *method,const char *data,size_t size,int has_data,const char *headers,const char *proxy,int set_proxy,long auth,const char *username,const char *password,size_t *response_size,long *status,char **response_headers,char **error) {
 struct response_buffer body={NULL,0,32*1024*1024},head={NULL,0,128*1024};struct curl_slist *fields=NULL;char *copy=strdup(headers),*save=NULL;
 for(char *line=strtok_r(copy,"\n",&save);line;line=strtok_r(NULL,"\n",&save))fields=curl_slist_append(fields,line);
 CURL *curl=request->handle;
 curl_easy_setopt(curl,CURLOPT_URL,url);curl_easy_setopt(curl,CURLOPT_CUSTOMREQUEST,method);
 curl_easy_setopt(curl,CURLOPT_POSTFIELDS,has_data?data:NULL);curl_easy_setopt(curl,CURLOPT_POSTFIELDSIZE,(long)size);
 curl_easy_setopt(curl,CURLOPT_NOBODY,strcmp(method,"HEAD")==0?1L:0L);
 curl_easy_setopt(curl,CURLOPT_HTTPHEADER,fields);curl_easy_setopt(curl,CURLOPT_FOLLOWLOCATION,1L);curl_easy_setopt(curl,CURLOPT_MAXREDIRS,10L);
 curl_easy_setopt(curl,CURLOPT_PROTOCOLS_STR,"http,https");curl_easy_setopt(curl,CURLOPT_REDIR_PROTOCOLS_STR,"http,https");
 curl_easy_setopt(curl,CURLOPT_CONNECTTIMEOUT_MS,5000L);curl_easy_setopt(curl,CURLOPT_TIMEOUT_MS,10000L);curl_easy_setopt(curl,CURLOPT_NOSIGNAL,1L);
 curl_easy_setopt(curl,CURLOPT_ACCEPT_ENCODING,"");curl_easy_setopt(curl,CURLOPT_HTTPAUTH,auth);curl_easy_setopt(curl,CURLOPT_USERNAME,username);curl_easy_setopt(curl,CURLOPT_PASSWORD,password);
 if(set_proxy)curl_easy_setopt(curl,CURLOPT_PROXY,proxy);
 curl_easy_setopt(curl,CURLOPT_WRITEFUNCTION,receive_data);curl_easy_setopt(curl,CURLOPT_WRITEDATA,&body);curl_easy_setopt(curl,CURLOPT_HEADERFUNCTION,receive_data);curl_easy_setopt(curl,CURLOPT_HEADERDATA,&head);
 CURLcode result=curl_easy_perform(curl);curl_easy_getinfo(curl,CURLINFO_RESPONSE_CODE,status);
 curl_easy_setopt(curl,CURLOPT_HTTPHEADER,NULL);curl_easy_setopt(curl,CURLOPT_POSTFIELDS,NULL);curl_slist_free_all(fields);free(copy);
 if(result!=CURLE_OK){*error=strdup(curl_easy_strerror(result));free(body.data);free(head.data);return NULL;}
 *response_size=body.size;*response_headers=head.data?head.data:strdup("");return body.data?body.data:strdup("");
}
