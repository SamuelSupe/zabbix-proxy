#include "native.h"
#include <libxml/parser.h>
#include <libxml/xmlIO.h>
#include <libxml/xmlerror.h>
#include <libxml/xmlreader.h>
#include <libxml/xpath.h>
#include <math.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

enum { xpath_result_limit=32*1024*1024 };
static pthread_once_t xml_init=PTHREAD_ONCE_INIT;

static void silent_xml_generic_error(void *ctx,const char *msg,...) {
 (void)ctx;
 (void)msg;
}
#if LIBXML_VERSION >= 21200
static void silent_xml_structured_error(void *userData,const xmlError *error) {
#else
static void silent_xml_structured_error(void *userData,xmlErrorPtr error) {
#endif
 (void)userData;
 (void)error;
}
static void init_xml_parser(void) {
 xmlInitParser();
 xmlSetGenericErrorFunc(NULL,silent_xml_generic_error);
 xmlSetStructuredErrorFunc(NULL,silent_xml_structured_error);
}

struct xpath_buffer { char *data; size_t length,capacity; };

static int xpath_write(void *context,const char *data,int size) {
 struct xpath_buffer *out=context;
 if(size<0||(size_t)size> (size_t)xpath_result_limit-out->length)return -1;
 size_t needed=out->length+(size_t)size+1;
 if(needed>out->capacity){
  size_t capacity=out->capacity?out->capacity*2:4096;
  while(capacity<needed)capacity*=2;
  if(capacity>xpath_result_limit+1)capacity=xpath_result_limit+1;
  char *grown=realloc(out->data,capacity);
  if(!grown)return -1;
  out->data=grown;out->capacity=capacity;
 }
 memcpy(out->data+out->length,data,(size_t)size);
 out->length+=(size_t)size;
 out->data[out->length]=0;
 return size;
}

static char *xpath_nodes(xmlDocPtr document,xmlNodeSetPtr nodes) {
 struct xpath_buffer result={0};
 xmlOutputBufferPtr writer=xmlOutputBufferCreateIO(xpath_write,NULL,&result,NULL);
 if(!writer)return NULL;
 int count=nodes?nodes->nodeNr:0;
 int failed=0;
 for(int i=0;i<count&&!failed&&!writer->error;i++){
  xmlNodePtr node=nodes->nodeTab[i];
  if(node->type==XML_ATTRIBUTE_NODE||node->type==XML_TEXT_NODE||node->type==XML_CDATA_SECTION_NODE){
   xmlChar *content=xmlNodeGetContent(node);
   if(content){
    failed=xmlOutputBufferWrite(writer,xmlStrlen(content),(char*)content)<0;
    xmlFree(content);
   }
  }else{
   xmlNodeDumpOutput(writer,document,node,0,0,NULL);
  }
 }
 failed=failed||writer->error;
 if(xmlOutputBufferClose(writer)<0)failed=1;
 if(failed){free(result.data);return NULL;}
 return result.data?result.data:strdup("");
}

// Use libxml's streaming reader so XPath keeps the DOM parser's encoding support.
const char *zxml_check(const char *value,int size) {
 pthread_once(&xml_init,init_xml_parser);
 xmlTextReaderPtr reader=xmlReaderForMemory(value,size,"input.xml",NULL,XML_PARSE_NONET|XML_PARSE_NOERROR|XML_PARSE_NOWARNING);
 if(!reader)return "invalid XML";
 const char *error=NULL;
 int nodes=0,tokens=0,status;
 while((status=xmlTextReaderRead(reader))==1){
  int type=xmlTextReaderNodeType(reader);
  if(type==XML_READER_TYPE_DOCUMENT_TYPE){error="DTD is not permitted";break;}
  if(type==XML_READER_TYPE_ELEMENT){
   nodes++;
   int attributes=xmlTextReaderAttributeCount(reader);
   if(attributes>0)tokens+=attributes;
   if(xmlTextReaderIsEmptyElement(reader))tokens++;
   if(nodes>100000||xmlTextReaderDepth(reader)>=256){error="XML complexity limit exceeded";break;}
  }
  if(++tokens>500000){error="XML complexity limit exceeded";break;}
 }
 if(status<0)error="invalid XML";
 xmlFreeTextReader(reader);
 return error;
}

char *zxpath(const char *value,int size,const char *path,int *empty,char **error) {
 pthread_once(&xml_init,init_xml_parser);
 xmlDocPtr document=xmlReadMemory(value,size,"input.xml",NULL,XML_PARSE_NONET|XML_PARSE_NOERROR|XML_PARSE_NOWARNING);
 if(!document){*error=strdup("invalid XML");return NULL;}
 if(document->intSubset||document->extSubset){xmlFreeDoc(document);*error=strdup("DTD is not permitted");return NULL;}
 xmlXPathContextPtr context=xmlXPathNewContext(document);
 if(!context){xmlFreeDoc(document);*error=strdup("cannot allocate XPath context");return NULL;}
 context->error=silent_xml_structured_error;
 context->userData=NULL;
 context->opLimit=1000000;
 xmlXPathObjectPtr result=xmlXPathEvalExpression((const xmlChar*)path,context);
 char *out=NULL;
 if(!result){*error=strdup("invalid XPath or operation limit exceeded");goto done;}
 if(empty)*empty=0;
 switch(result->type) {
 case XPATH_NODESET: {
  if(empty)*empty=!result->nodesetval||result->nodesetval->nodeNr==0;
  out=xpath_nodes(document,result->nodesetval);
  break;
 }
 case XPATH_STRING:
  if(result->stringval&&xmlStrlen(result->stringval)<=xpath_result_limit)
   out=strdup((char*)result->stringval);
  break;
 case XPATH_BOOLEAN:out=strdup(result->boolval?"1":"0");break;
 case XPATH_NUMBER: {
  if(!isfinite(result->floatval)){*error=strdup("invalid XPath number");break;}
  char text[64];snprintf(text,sizeof(text),"%.17g",result->floatval);out=strdup(text);break;
 }
 default:*error=strdup("unsupported XPath result");
 }
 if(!out&&!*error)*error=strdup("XPath result exceeds limit or could not be allocated");
 done:if(result)xmlXPathFreeObject(result);xmlXPathFreeContext(context);xmlFreeDoc(document);return out;
}
