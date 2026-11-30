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
zconn *zconnect(zcontext*,int,int,const char*,zconfig*,char**);
const char *zidentity(zconn*); const char *zissuer(zconn*); const char *zsubject(zconn*);
const char *zprotocol(zconn*);
int zread(zconn*,void*,int,int*); int zwrite(zconn*,const void*,int,int*); void zclose(zconn*);
typedef struct zregex zregex;
zregex *zregex_compile(const char*);
void zregex_free(zregex*);
char **zregex_at(zregex*,const char*,size_t,size_t,size_t*,size_t*,int*,char**);void zstrings_free(char**,int);
char *zxpath(const char*,int,const char*,int*,char**);
typedef struct zjsengine zjsengine;
zjsengine*zjs_new(const char*,char**);
void zjs_free(zjsengine*);void zjs_forget(zjsengine*,const char*,int);
char*zjs_eval(zjsengine*,const char*,const char*,const char*,int*,int*,char**);
typedef struct zhttp zhttp;
zhttp *zhttp_new(void);void zhttp_free(zhttp*);
char *zhttp_request(zhttp*,const char*,const char*,const char*,size_t,int,const char*,const char*,int,int,long,const char*,const char*,size_t*,long*,char**,char**);
