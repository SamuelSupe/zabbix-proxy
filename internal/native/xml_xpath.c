#include "native.h"
#include <libxml/parser.h>
#include <libxml/xpath.h>
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

char *zxpath(const char *value,int size,const char *path,int *empty,char **error) {
 xmlDocPtr document=xmlReadMemory(value,size,"input.xml",NULL,XML_PARSE_NONET|XML_PARSE_NOERROR|XML_PARSE_NOWARNING);
 if(!document){*error=strdup("invalid XML");return NULL;}
 if(document->intSubset||document->extSubset){xmlFreeDoc(document);*error=strdup("DTD is not permitted");return NULL;}
 xmlXPathContextPtr context=xmlXPathNewContext(document);xmlXPathObjectPtr result=xmlXPathEvalExpression((xmlChar*)path,context);char *out=NULL;
 if(!result){*error=strdup("invalid XPath");goto done;}
 if(empty)*empty=0;
 switch(result->type) {
 case XPATH_NODESET: {
  xmlBufferPtr buffer=xmlBufferCreate();int count=result->nodesetval?result->nodesetval->nodeNr:0;
  if(empty)*empty=count==0;
  for(int i=0;i<count;i++)xmlNodeDump(buffer,document,result->nodesetval->nodeTab[i],0,0);
  out=strdup(buffer->content?(char*)buffer->content:"");xmlBufferFree(buffer);break;
 }
 case XPATH_STRING:out=strdup((char*)result->stringval);break;
 case XPATH_BOOLEAN:out=strdup(result->boolval?"1":"0");break;
 case XPATH_NUMBER: {
  if(!isfinite(result->floatval)){*error=strdup("invalid XPath number");break;}
  char text[64];snprintf(text,sizeof(text),"%.17g",result->floatval);out=strdup(text);break;
 }
 default:*error=strdup("unsupported XPath result");
 }
 done:if(result)xmlXPathFreeObject(result);xmlXPathFreeContext(context);xmlFreeDoc(document);return out;
}
