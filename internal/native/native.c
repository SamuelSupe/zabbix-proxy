#include "native.h"
#include <openssl/ssl.h>
#include <openssl/err.h>
#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <unistd.h>
#define PCRE2_CODE_UNIT_WIDTH 8
#include <pcre2.h>
#include <libxml/parser.h>
#include <libxml/xpath.h>
#include <duktape.h>
struct entry {char *id;uchar key[256];unsigned int n;struct entry *next;};
struct zconfig {uintptr_t server_keys;struct entry *keys;const char *client;char identity[512];};
struct zconn {SSL *ssl;char issuer[4096],subject[4096],identity[512];};
zconfig *zconfig_new(uintptr_t server_keys) {
 zconfig *config = calloc(1, sizeof(*config));
 if (config) config->server_keys = server_keys;
 return config;
}
int zconfig_key(zconfig*c,const char*id,const uchar*k,int n){
 struct entry *e=calloc(1,sizeof(*e));
 if(!e)return 0;
 e->id=strdup(id);
 if(!e->id){free(e);return 0;}
 memcpy(e->key,k,n);e->n=n;e->next=c->keys;c->keys=e;
 return 1;
}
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
static void dn(X509_NAME*n,char*out,size_t max){BIO*b=BIO_new(BIO_s_mem());if(!b)return;X509_NAME_print_ex(b,n,0,XN_FLAG_RFC2253);int len=BIO_read(b,out,max-1);out[len>0?len:0]=0;BIO_free(b);}
zcontext *zcontext_new(int server,int psk,const char*ca,const char*crl,const char*cert,const char*key) {
 SSL_CTX *ctx=SSL_CTX_new(TLS_method());
 if(!ctx)return NULL;
 SSL_CTX_set_min_proto_version(ctx,TLS1_2_VERSION);
 SSL_CTX_set_options(ctx,SSL_OP_NO_RENEGOTIATION|SSL_OP_NO_TICKET);
 int psk_client=!server&&psk;
 int psk_server=server&&psk;
 // OpenSSL legacy PSK callbacks support TLS 1.3 with the SHA-256 binder.
 if(psk_client&&SSL_CTX_set_ciphersuites(ctx,"TLS_CHACHA20_POLY1305_SHA256:TLS_AES_128_GCM_SHA256")!=1)goto fail;
 SSL_CTX_set_session_cache_mode(ctx,SSL_SESS_CACHE_OFF);
 const char*suites=psk_client?"DHE-PSK-AES128-GCM-SHA256:PSK-AES128-GCM-SHA256:PSK-AES128-CBC-SHA256:PSK-AES256-CBC-SHA":
  psk_server?"ECDHE+AESGCM:DHE-PSK-AES128-GCM-SHA256:PSK-AES128-GCM-SHA256:PSK-AES128-CBC-SHA256:PSK-AES256-CBC-SHA":"ECDHE+AESGCM";
 if(SSL_CTX_set_cipher_list(ctx,suites)!=1)goto fail;
 if(!psk_client&&*ca){
  if(SSL_CTX_load_verify_locations(ctx,ca,NULL)!=1)goto fail;
  SSL_CTX_set_verify(ctx,SSL_VERIFY_PEER|(server?SSL_VERIFY_FAIL_IF_NO_PEER_CERT:0),NULL);
 }
 if(!psk_client&&*crl){
  if(!*ca||X509_STORE_load_file(SSL_CTX_get_cert_store(ctx),crl)!=1||X509_STORE_set_flags(SSL_CTX_get_cert_store(ctx),X509_V_FLAG_CRL_CHECK|X509_V_FLAG_CRL_CHECK_ALL)!=1)goto fail;
 }
 if(!psk_client&&*cert){
  if(SSL_CTX_use_certificate_chain_file(ctx,cert)!=1||SSL_CTX_use_PrivateKey_file(ctx,key,SSL_FILETYPE_PEM)!=1||SSL_CTX_check_private_key(ctx)!=1)goto fail;
 }
 if(psk_server){
  if(SSL_CTX_set_dh_auto(ctx,1)!=1)goto fail;
  SSL_CTX_set_psk_server_callback(ctx,server_psk);
 }
 if(psk_client)SSL_CTX_set_psk_client_callback(ctx,client_psk);
 return (zcontext*)ctx;
 fail:
 SSL_CTX_free(ctx);return NULL;
}
int zcontext_acquire(zcontext*ctx){return SSL_CTX_up_ref((SSL_CTX*)ctx);}
void zcontext_release(zcontext*ctx){SSL_CTX_free((SSL_CTX*)ctx);}

zconn *zconnect(zcontext *context,int fd,int server,const char*identity,zconfig*c,char**err){
 zconn*z=calloc(1,sizeof(*z));if(!z)goto fail;
 c->client=identity;
 z->ssl=SSL_new((SSL_CTX*)context);if(!z->ssl)goto fail;
 // TLS 1.3 external PSKs are represented as resumed sessions. A context is
 // required when the shared listener also verifies certificate peers.
 if(server&&SSL_set_session_id_context(z->ssl,(const unsigned char*)"Zbx",3)!=1)goto fail;
 SSL_set_app_data(z->ssl,c);if(SSL_set_fd(z->ssl,fd)!=1)goto fail;
 for(;;){
  ERR_clear_error();errno=0;
  int result=server?SSL_accept(z->ssl):SSL_connect(z->ssl);
  if(result==1)break;
  int saved=errno;
  if(SSL_get_error(z->ssl,result)!=SSL_ERROR_SYSCALL||saved!=EINTR)goto fail;
 }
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
static int zio(zconn*z,const void*p,int n,int write,int*system_error){
 for(;;){
  ERR_clear_error();errno=0;
  int result=write?SSL_write(z->ssl,p,n):SSL_read(z->ssl,(void*)p,n);
  if(result>0)return result;
  int saved=errno;
  int error=SSL_get_error(z->ssl,result);
  if(error==SSL_ERROR_ZERO_RETURN)return 0;
  if(error==SSL_ERROR_SYSCALL&&saved==EINTR)continue;
  if(error==SSL_ERROR_SYSCALL)*system_error=saved;
  return -1;
 }
}
int zread(zconn*z,void*p,int n,int*error){return zio(z,p,n,0,error);}
int zwrite(zconn*z,const void*p,int n,int*error){return zio(z,p,n,1,error);}
void zclose(zconn*z){if(z){if(z->ssl)SSL_free(z->ssl);free(z);}}
zregex *zregex_compile(const char*pattern){
 int error;PCRE2_SIZE offset;
 pcre2_code *code=pcre2_compile((PCRE2_SPTR)pattern,PCRE2_ZERO_TERMINATED,PCRE2_UTF,&error,&offset,NULL);
 if(code)pcre2_jit_compile(code,PCRE2_JIT_COMPLETE);
 return (zregex*)code;
}
void zregex_free(zregex*pattern){pcre2_code_free((pcre2_code*)pattern);}
size_t *zregex_at(zregex*pattern,const char*input,size_t size,size_t offset,int*count,char**err){
 pcre2_code *code=(pcre2_code*)pattern;
 pcre2_match_data *match=pcre2_match_data_create_from_pattern(code,NULL);
 pcre2_match_context *ctx=pcre2_match_context_create(NULL);
 size_t *out=NULL;
 if(!match||!ctx){
  *err=strdup("cannot allocate PCRE2 match");
  goto done;
 }
 pcre2_set_match_limit(ctx,1000000);
 pcre2_set_depth_limit(ctx,1000);
 int n=pcre2_match(code,(PCRE2_SPTR)(size?input:""),size,offset,0,match,ctx);
 if(n>0){
  size_t bytes=2*(size_t)n*sizeof(*out);
  out=malloc(bytes);
  if(!out){*err=strdup("cannot allocate PCRE2 captures");goto done;}
  memcpy(out,pcre2_get_ovector_pointer(match),bytes);
  *count=n;
 }else if(n!=PCRE2_ERROR_NOMATCH)*err=strdup("PCRE2 match limit or input error");
 done:
 pcre2_match_context_free(ctx);pcre2_match_data_free(match);
 return out;
}
extern char *zjs_call_go(char*);
static duk_ret_t js_push_reply(duk_context*ctx,void*reply){
 duk_push_string(ctx,reply);
 return 1;
}
static duk_ret_t js_bridge(duk_context*ctx){
 char*out=zjs_call_go((char*)duk_require_string(ctx,0));
 if(!out)return DUK_RET_ERROR;
 int status=duk_safe_call(ctx,js_push_reply,out,0,1);
 free(out);
 if(status!=DUK_EXEC_SUCCESS)return duk_throw(ctx);
 return 1;
}
struct heap_budget {size_t used;int oom;};
typedef union {size_t size;max_align_t align;} js_allocation;
static void *js_alloc(void*ud,duk_size_t size){
 struct heap_budget*b=ud;
 if(!size)return NULL;
 js_allocation*p=size<=512*1024*1024-b->used?malloc(size+sizeof(*p)):NULL;
 if(!p){b->oom=1;return NULL;}
 p->size=size;b->used+=size;return p+1;
}
static void js_free(void*ud,void*ptr){if(!ptr)return;struct heap_budget*b=ud;js_allocation*p=((js_allocation*)ptr)-1;b->used-=p->size;free(p);}
static void *js_realloc(void*ud,void*ptr,duk_size_t size){
 if(!ptr)return js_alloc(ud,size);
 if(!size){js_free(ud,ptr);return NULL;}
 struct heap_budget*b=ud;js_allocation*p=((js_allocation*)ptr)-1;size_t old=p->size;
 p=size<=512*1024*1024-(b->used-old)?realloc(p,size+sizeof(*p)):NULL;
 if(!p){b->oom=1;return NULL;}
 p->size=size;b->used=b->used-old+size;return p+1;
}
static void js_fatal(void *ud,const char *message){
 static const char diagnostic[]="fatal Duktape worker error\n";
 (void)write(STDERR_FILENO,diagnostic,sizeof(diagnostic)-1);
 _exit(1);
}

struct zjsengine {struct heap_budget budget;duk_context*ctx;char*prelude;};
size_t zjs_heap_used(zjsengine*e){return e->budget.used;}
int zjs_heap_oom(zjsengine*e){return e->budget.oom;}
zjsengine*zjs_new(const char*prelude,char**err){
 zjsengine*e=calloc(1,sizeof(*e));if(!e){*err=strdup("cannot allocate JavaScript engine");return NULL;}
 e->prelude=strdup(prelude);
 e->ctx=duk_create_heap(js_alloc,js_realloc,js_free,&e->budget,js_fatal);
 if(!e->ctx||!e->prelude){*err=strdup("cannot allocate JavaScript heap");zjs_free(e);return NULL;}
 return e;
}
void zjs_free(zjsengine*e){if(e){if(e->ctx)duk_destroy_heap(e->ctx);free(e->prelude);free(e);}}
struct js_key {const char*key;int scope;};
static duk_ret_t js_delete_compiled(duk_context*ctx,void*user){
 duk_push_global_stash(ctx);duk_del_prop_string(ctx,-1,"bytecode");return 0;
}
static duk_ret_t js_forget(duk_context*ctx,void*user){
 struct js_key *key=user;
 duk_push_heap_stash(ctx);
 if(key->scope)duk_del_prop_string(ctx,-1,key->key);
 else if(duk_get_prop_string(ctx,-1,key->key)){
  duk_context *scope=duk_get_context(ctx,-1);
  if(duk_safe_call(scope,js_delete_compiled,NULL,0,0)!=DUK_EXEC_SUCCESS)return DUK_RET_ERROR;
 }
 return 0;
}
int zjs_forget(zjsengine*e,const char*key,int scope){
 struct js_key request={key,scope};
 return duk_safe_call(e->ctx,js_forget,&request,0,0)==DUK_EXEC_SUCCESS;
}
struct js_invocation {const char *key,*code,*value,*prelude;int *execution,*discard;char **error;char *result;struct heap_budget *budget;};
static duk_ret_t js_init_scope(duk_context*ctx,void*prelude){
 duk_push_c_function(ctx,js_bridge,1);duk_put_global_string(ctx,"__zbx_call");
 duk_eval_string(ctx,(const char *)prelude);
 return 1;
}
static duk_ret_t js_invoke(duk_context*ctx,void*user){
 struct js_invocation *req=user;
 duk_push_global_stash(ctx);
 if(!duk_get_prop_string(ctx,-1,"bytecode")){
  duk_pop(ctx);
  size_t size=strlen(req->code)+50;
  char *wrapped=malloc(size);
  if(!wrapped){req->budget->oom=1;return DUK_RET_ERROR;}
  snprintf(wrapped,size,"function(value){%s\n}",req->code);
  int failed=duk_pcompile_string(ctx,DUK_COMPILE_FUNCTION,wrapped);
  free(wrapped);
  if(failed)return duk_throw(ctx);
  duk_dump_function(ctx);duk_dup(ctx,-1);duk_put_prop_string(ctx,-3,"bytecode");
 }
 duk_remove(ctx,-2);duk_load_function(ctx);duk_push_string(ctx,req->value);
 *req->execution=2;
 duk_call(ctx,1);
 *req->execution=1;
 return 1;
}
static duk_ret_t js_eval_scope(duk_context*ctx,void*user){
 struct js_invocation *req=user;
 duk_push_heap_stash(ctx);
 duk_context *scope;
 if(duk_get_prop_string(ctx,-1,req->key))scope=duk_get_context(ctx,-1);
 else {
  duk_pop(ctx);
  duk_push_thread_new_globalenv(ctx);
  scope=duk_get_context(ctx,-1);
  if(duk_safe_call(scope,js_init_scope,(void*)req->prelude,0,1)!=DUK_EXEC_SUCCESS){
   *req->error=strdup(duk_safe_to_string(scope,-1));
   goto cleanup;
  }
  duk_set_top(scope,0);
  duk_dup(ctx,-1);duk_put_prop_string(ctx,-3,req->key);
 }
 if(duk_safe_call(scope,js_invoke,req,0,1)!=DUK_EXEC_SUCCESS)*req->error=strdup(duk_safe_to_string(scope,-1));
 else if(duk_is_null(scope,-1))*req->discard=1;
 else if(duk_is_undefined(scope,-1))*req->error=strdup("script returned undefined");
 else req->result=strdup(duk_safe_to_string(scope,-1));
 cleanup:
 duk_set_top(scope,0);
 return 0;
}
char*zjs_eval(zjsengine*e,const char*key,const char*code,const char*value,int*discard,int*execution,char**err){
 struct js_invocation req={key,code,value,e->prelude,execution,discard,err,NULL,&e->budget};
 if(duk_safe_call(e->ctx,js_eval_scope,&req,0,1)!=DUK_EXEC_SUCCESS){
  const char *msg=duk_get_string(e->ctx,-1);
  *err=strdup(msg?msg:"JavaScript execution failed or out of memory");
 }
 if(!req.result&&!*discard&&!*err)e->budget.oom=1;
 duk_set_top(e->ctx,0);return req.result;
}
