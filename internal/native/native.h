#ifndef ZABBIX_PROXY_NATIVE_H
#define ZABBIX_PROXY_NATIVE_H

#include <stddef.h>
#include <stdint.h>
typedef unsigned char uchar;
typedef struct zconfig zconfig;
typedef struct zconn zconn;
typedef struct zcontext zcontext;
zconfig *zconfig_new(uintptr_t);
void zconfig_free(zconfig*);
int zconfig_key(zconfig*, const char*,const uchar*,int);
zcontext *zcontext_new(int,int,const char*,const char*,const char*,const char*);
int zcontext_acquire(zcontext*);
void zcontext_release(zcontext*);
zconn *zconnect(zcontext*,int,const char*,zconfig*);
int zset_servername(zconn*,const char*,int);
int zhandshake_step(zconn*,int*);
int zbio_feed(zconn*,const void*,int);
int zbio_drain(zconn*,void*,int);
enum { ZTLS_WANT_READ = -2, ZTLS_WANT_WRITE = -3 };
const char *zidentity(zconn*); const char *zissuer(zconn*); const char *zsubject(zconn*);
const char *zprotocol(zconn*);
int zread_step(zconn*,void*,int); int zwrite_step(zconn*,const void*,int); void zclose(zconn*);
typedef struct zregex zregex;
zregex *zregex_compile(const char*);
void zregex_free(zregex*);
size_t *zregex_at(zregex*,const char*,size_t,size_t,int*,char**);
const char *zxml_check(const char*,int);
char *zxpath(const char*,int,const char*,int*,char**);
typedef struct zjsengine zjsengine;
zjsengine*zjs_new(const char*,char**);
size_t zjs_heap_used(zjsengine*);int zjs_heap_oom(zjsengine*);
void zjs_free(zjsengine*);int zjs_forget(zjsengine*,const char*,int);
char*zjs_eval(zjsengine*,const char*,const char*,size_t,const char*,size_t,size_t*,int*,int*,char**);
typedef struct { char *json, *text; size_t text_size; } zjs_reply;
typedef struct zhttp zhttp;
typedef struct zhttp_share zhttp_share;
zhttp_share *zhttp_share_new(void);
void zhttp_share_free(zhttp_share*);
zhttp *zhttp_new(zhttp_share*);void zhttp_free(zhttp*);
char *zhttp_request(zhttp*,const char*,const char*,const char*,size_t,int,const char*,const char*,int,int,long,const char*,const char*,long,long,size_t*,long*,char**,char**);

#endif
