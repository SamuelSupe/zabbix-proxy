#include "native.h"
#include <openssl/ssl.h>
#include <openssl/err.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#define PCRE2_CODE_UNIT_WIDTH 8
#include <pcre2.h>
#include <libxml/parser.h>
#include <libxml/xpath.h>
#include <duktape.h>
struct entry {char *id;uchar key[256];unsigned int n;struct entry *next;};
struct zconfig {uintptr_t server_keys;struct entry *keys;const char *client;char identity[512];};
struct zconn {SSL_CTX *ctx;SSL *ssl;char issuer[4096],subject[4096],identity[512];};
zconfig *zconfig_new(uintptr_t server_keys) {
 zconfig *config = calloc(1, sizeof(*config));
 if (config) config->server_keys = server_keys;
 return config;
}
void zconfig_key(zconfig*c,const char*id,const uchar*k,int n){struct entry *e=calloc(1,sizeof(*e));e->id=strdup(id);memcpy(e->key,k,n);e->n=n;e->next=c->keys;c->keys=e;}
void zconfig_free(zconfig*c){struct entry *e=c->keys;while(e){struct entry*n=e->next;free(e->id);OPENSSL_cleanse(e->key,sizeof(e->key));free(e);e=n;}free(c);}
extern unsigned int zlookup_psk(uintptr_t, char *, unsigned char *, unsigned int);
static unsigned int server_psk(SSL *ssl, const char *id, unsigned char *key, unsigned int capacity) {
 zconfig *config = SSL_get_app_data(ssl);
 if (!config || !id || strlen(id) >= sizeof(config->identity)) return 0;
 unsigned int size = 0;
 if (config->server_keys) {
  size = zlookup_psk(config->server_keys, (char *)id, key, capacity);
 } else {
  for (struct entry *e = config->keys; e; e = e->next) {
   if (!strcmp(id,e->id) && e->n <= capacity) {size=e->n;memcpy(key,e->key,size);break;}
  }
 }
 if (size) strcpy(config->identity, id);
 return size;
}
static unsigned int client_psk(SSL*s,const char*hint,char*id,unsigned int maxid,unsigned char*key,unsigned int max){zconfig*c=SSL_get_app_data(s);if(!c)return 0;for(struct entry*e=c->keys;e;e=e->next)if(strcmp(c->client,e->id)==0&&strlen(e->id)<maxid&&strlen(e->id)<sizeof(c->identity)&&e->n<=max){strcpy(id,e->id);strcpy(c->identity,e->id);memcpy(key,e->key,e->n);return e->n;}return 0;}
static void dn(X509_NAME*n,char*out,size_t max){BIO*b=BIO_new(BIO_s_mem());X509_NAME_print_ex(b,n,0,XN_FLAG_RFC2253);int len=BIO_read(b,out,max-1);out[len>0?len:0]=0;BIO_free(b);}
zconn *zconnect(int fd,int server,const char*ca,const char*crl,const char*cert,const char*key,const char*identity,zconfig*c,char**err){
 zconn*z=calloc(1,sizeof(*z));z->ctx=SSL_CTX_new(TLS_method());if(!z->ctx)goto fail;SSL_CTX_set_min_proto_version(z->ctx,TLS1_2_VERSION);SSL_CTX_set_options(z->ctx,SSL_OP_NO_RENEGOTIATION|SSL_OP_NO_TICKET);
 // OpenSSL's legacy PSK callbacks also support TLS 1.3 with a SHA-256 binder,
 // matching Zabbix. Certificate handshakes retain OpenSSL's default suites.
 if(!server&&*identity&&SSL_CTX_set_ciphersuites(z->ctx,"TLS_CHACHA20_POLY1305_SHA256:TLS_AES_128_GCM_SHA256")!=1)goto fail;
 SSL_CTX_set_session_cache_mode(z->ctx,SSL_SESS_CACHE_OFF);
 SSL_CTX_set_cipher_list(z->ctx,"ECDHE+AESGCM:DHE-PSK-AES128-GCM-SHA256:PSK-AES128-GCM-SHA256:PSK-AES128-CBC-SHA256:PSK-AES256-CBC-SHA");
 if(*ca){if(SSL_CTX_load_verify_locations(z->ctx,ca,NULL)!=1)goto fail;SSL_CTX_set_verify(z->ctx,SSL_VERIFY_PEER|(server?SSL_VERIFY_FAIL_IF_NO_PEER_CERT:0),NULL);}
 if(*crl){if(!*ca||X509_STORE_load_file(SSL_CTX_get_cert_store(z->ctx),crl)!=1||X509_STORE_set_flags(SSL_CTX_get_cert_store(z->ctx),X509_V_FLAG_CRL_CHECK|X509_V_FLAG_CRL_CHECK_ALL)!=1)goto fail;}
 if(*cert){if(SSL_CTX_use_certificate_chain_file(z->ctx,cert)!=1||SSL_CTX_use_PrivateKey_file(z->ctx,key,SSL_FILETYPE_PEM)!=1||SSL_CTX_check_private_key(z->ctx)!=1)goto fail;}
 SSL_CTX_set_psk_server_callback(z->ctx,server_psk);SSL_CTX_set_psk_client_callback(z->ctx,client_psk);c->client=identity;
 z->ssl=SSL_new(z->ctx);if(!z->ssl)goto fail;
 // TLS 1.3 external PSKs are represented as resumed sessions. A context is
 // required when the shared listener also verifies certificate peers.
 if(server&&SSL_set_session_id_context(z->ssl,(const unsigned char*)"Zbx",3)!=1)goto fail;
 SSL_set_app_data(z->ssl,c);SSL_set_fd(z->ssl,fd);if((server?SSL_accept(z->ssl):SSL_connect(z->ssl))!=1)goto fail;
 // SSL_get_psk_identity is NULL for TLS 1.3 on some supported OpenSSL versions.
 // A callback invocation alone is not proof that the peer selected its PSK.
 const char*pi=SSL_get_psk_identity(z->ssl);if(SSL_version(z->ssl)>=TLS1_3_VERSION&&SSL_session_reused(z->ssl)&&*c->identity)pi=c->identity;
 if(!server&&*identity&&!pi)goto fail;
 if(pi)snprintf(z->identity,sizeof(z->identity),"%s",pi);
 X509*peer=SSL_get1_peer_certificate(z->ssl);if(peer){if(SSL_get_verify_result(z->ssl)!=X509_V_OK){X509_free(peer);goto fail;}dn(X509_get_subject_name(peer),z->subject,sizeof(z->subject));dn(X509_get_issuer_name(peer),z->issuer,sizeof(z->issuer));X509_free(peer);}else if(!pi)goto fail;
 SSL_set_app_data(z->ssl,NULL);return z;
 fail:*err=strdup("handshake or certificate validation failed");zclose(z);return NULL;
}
const char*zidentity(zconn*z){return z->identity;}const char*zissuer(zconn*z){return z->issuer;}const char*zsubject(zconn*z){return z->subject;}
const char*zprotocol(zconn*z){return SSL_get_version(z->ssl);}
int zread(zconn*z,void*p,int n){return SSL_read(z->ssl,p,n);}int zwrite(zconn*z,const void*p,int n){return SSL_write(z->ssl,p,n);}void zclose(zconn*z){if(z->ssl)SSL_free(z->ssl);if(z->ctx)SSL_CTX_free(z->ctx);free(z);}
char**zregex_at(const char*p,const char*v,size_t size,size_t offset,size_t*begin,size_t*end,int*count,char**err){int code;PCRE2_SIZE off;pcre2_code*c=pcre2_compile((PCRE2_SPTR)p,PCRE2_ZERO_TERMINATED,PCRE2_UTF,&code,&off,NULL);if(!c){*err=strdup("invalid PCRE2 expression");return NULL;}pcre2_match_data*m=pcre2_match_data_create_from_pattern(c,NULL);pcre2_match_context*ctx=pcre2_match_context_create(NULL);pcre2_set_match_limit(ctx,1000000);pcre2_set_depth_limit(ctx,1000);int n=pcre2_match(c,(PCRE2_SPTR)v,size,offset,0,m,ctx);char**out=NULL;if(n>0){out=calloc(n,sizeof(char*));PCRE2_SIZE*o=pcre2_get_ovector_pointer(m);*begin=o[0];*end=o[1];for(int i=0;i<n;i++)out[i]=o[2*i]==PCRE2_UNSET?strdup(""):strndup(v+o[2*i],o[2*i+1]-o[2*i]);*count=n;}else if(n!=PCRE2_ERROR_NOMATCH)*err=strdup("PCRE2 match limit or input error");pcre2_match_context_free(ctx);pcre2_match_data_free(m);pcre2_code_free(c);return out;}
void zstrings_free(char**p,int n){for(int i=0;i<n;i++)free(p[i]);free(p);}
extern char *zjs_call_go(char*);
static duk_ret_t js_bridge(duk_context*ctx){char*out=zjs_call_go((char*)duk_require_string(ctx,0));if(!out)return DUK_RET_ERROR;duk_push_string(ctx,out);free(out);return 1;}
struct heap_budget {size_t used;};
static void *js_alloc(void*ud,duk_size_t size){struct heap_budget*b=ud;if(!size||size>512*1024*1024-b->used)return NULL;size_t*p=malloc(size+sizeof(size_t));if(!p)return NULL;*p=size;b->used+=size;return p+1;}
static void js_free(void*ud,void*ptr){if(!ptr)return;struct heap_budget*b=ud;size_t*p=((size_t*)ptr)-1;b->used-=*p;free(p);}
static void *js_realloc(void*ud,void*ptr,duk_size_t size){if(!ptr)return js_alloc(ud,size);if(!size){js_free(ud,ptr);return NULL;}struct heap_budget*b=ud;size_t*p=((size_t*)ptr)-1;size_t old=*p;if(size>512*1024*1024-(b->used-old))return NULL;p=realloc(p,size+sizeof(size_t));if(!p)return NULL;*p=size;b->used=b->used-old+size;return p+1;}

struct zjsengine {struct heap_budget budget;duk_context*ctx;};
zjsengine*zjs_new(const char*prelude,char**err){
 zjsengine*e=calloc(1,sizeof(*e));e->ctx=duk_create_heap(js_alloc,js_realloc,js_free,&e->budget,NULL);
 if(!e->ctx){*err=strdup("cannot allocate JavaScript heap");free(e);return NULL;}
 duk_push_c_function(e->ctx,js_bridge,1);duk_put_global_string(e->ctx,"__zbx_call");
 if(duk_peval_string(e->ctx,prelude)!=0){*err=strdup(duk_safe_to_string(e->ctx,-1));duk_destroy_heap(e->ctx);free(e);return NULL;}
 duk_set_top(e->ctx,0);return e;
}
void zjs_free(zjsengine*e){if(e){duk_destroy_heap(e->ctx);free(e);}}
void zjs_forget(zjsengine*e,const char*key){duk_push_heap_stash(e->ctx);duk_del_prop_string(e->ctx,-1,key);duk_pop(e->ctx);}
char*zjs_eval(zjsengine*e,const char*key,const char*code,const char*value,int*discard,int*execution,char**err){
 duk_context*ctx=e->ctx;duk_set_top(ctx,0);duk_gc(ctx,0);duk_push_heap_stash(ctx);
 if(!duk_get_prop_string(ctx,-1,key)){
  duk_pop(ctx);size_t size=strlen(code)+50;char*wrapped=malloc(size);snprintf(wrapped,size,"(function(value){%s\n})",code);
  int failed=duk_peval_string(ctx,wrapped);free(wrapped);
  if(failed){*err=strdup(duk_safe_to_string(ctx,-1));duk_set_top(ctx,0);return NULL;}
  duk_dump_function(ctx);duk_dup(ctx,-1);duk_put_prop_string(ctx,-3,key);
 }
 duk_remove(ctx,-2);duk_load_function(ctx);duk_push_string(ctx,value);char*out=NULL;
 if(duk_pcall(ctx,1)!=0){*execution=2;*err=strdup(duk_safe_to_string(ctx,-1));}
 else {*execution=1;
 if(duk_is_null(ctx,-1))*discard=1;
 else if(duk_is_undefined(ctx,-1))*err=strdup("script returned undefined");
 else out=strdup(duk_safe_to_string(ctx,-1));}
 duk_set_top(ctx,0);return out;
}
