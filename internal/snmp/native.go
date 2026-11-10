package snmp

/*
#cgo pkg-config: netsnmp
#include <net-snmp/net-snmp-config.h>
#include <net-snmp/net-snmp-includes.h>
#include <stdlib.h>
#include <stdint.h>

static void proxy_snmp_init(void) {
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_DISABLE_PERSISTENT_LOAD,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_DISABLE_PERSISTENT_SAVE,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_MIB_ERRORS,0);
 netsnmp_ds_set_int(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_MIB_WARNINGS,0);
 if(!getenv("MIBS"))setenv("MIBS","",0);
 init_mib();
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_PRINT_NUMERIC_OIDS,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_PRINT_NUMERIC_ENUM,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_NUMERIC_TIMETICKS,1);
 netsnmp_ds_set_int(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_OID_OUTPUT_FORMAT,NETSNMP_OID_OUTPUT_NUMERIC);
}
static char *proxy_snmp_oid(const char *name) {
 oid ids[MAX_OID_LEN];size_t n=MAX_OID_LEN;
 if(!snmp_parse_oid(name,ids,&n))return NULL;
 char *out=calloc(MAX_OID_LEN*12+1,1);size_t at=0;
 for(size_t i=0;i<n;i++)at+=snprintf(out+at,MAX_OID_LEN*12-at,".%lu",(unsigned long)ids[i]);
 return out;
}
static int proxy_snmp_has_hint(const char *name) {
 oid ids[MAX_OID_LEN];size_t n=MAX_OID_LEN;
 if(!snmp_parse_oid(name,ids,&n))return 0;
 struct tree *node=get_tree(ids,n,get_tree_head());
 return node && node->hint;
}
static char *proxy_snmp_format(const char *name,int type,const void *data,size_t len,uint64_t integer,double real,int whole) {
 oid ids[MAX_OID_LEN],value_oid[MAX_OID_LEN];size_t n=MAX_OID_LEN,vn=MAX_OID_LEN;
 if(!snmp_parse_oid(name,ids,&n))return NULL;
 long number=(long)integer;struct counter64 big={integer>>32,integer&0xffffffff};float fp=(float)real;
 const void *value=data;size_t size=len;
 switch(type) {
 case ASN_INTEGER:case ASN_COUNTER:case ASN_GAUGE:case ASN_TIMETICKS:case ASN_UINTEGER:value=&number;size=sizeof(number);break;
 case ASN_COUNTER64:value=&big;size=sizeof(big);break;
 case ASN_OBJECT_ID:if(!snmp_parse_oid((const char*)data,value_oid,&vn))return NULL;value=value_oid;size=vn*sizeof(oid);break;
 case ASN_OPAQUE_FLOAT:value=&fp;size=sizeof(fp);break;
 case ASN_OPAQUE_DOUBLE:value=&real;size=sizeof(real);break;
 }
 netsnmp_variable_list *var=NULL;
 if(!snmp_varlist_add_variable(&var,ids,n,type,value,size))return NULL;
 size_t cap=262144;char *out=malloc(cap);
 int result=whole?snprint_variable(out,cap,ids,n,var):snprint_value(out,cap,ids,n,var);
 snmp_free_varbind(var);if(result<0){free(out);return NULL;}return out;
}
*/
import "C"

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/gosnmp/gosnmp"
)

var mibMu sync.Mutex
var mibOnce sync.Once

func hasDisplayHint(name string) bool {
	resolved, err := ResolveOID(name)
	if err != nil {
		return false
	}
	mibMu.Lock()
	defer mibMu.Unlock()
	s := C.CString(resolved)
	defer C.free(unsafe.Pointer(s))
	return C.proxy_snmp_has_hint(s) != 0
}

// Standard aliases also work on distributions that omit IETF MIB text files.
var standardOIDs = map[string]string{
	"sysDescr": "1.3.6.1.2.1.1.1", "sysObjectID": "1.3.6.1.2.1.1.2", "sysUpTime": "1.3.6.1.2.1.1.3", "sysContact": "1.3.6.1.2.1.1.4", "sysName": "1.3.6.1.2.1.1.5", "sysLocation": "1.3.6.1.2.1.1.6", "sysServices": "1.3.6.1.2.1.1.7",
	"ifNumber": "1.3.6.1.2.1.2.1", "ifTable": "1.3.6.1.2.1.2.2", "ifEntry": "1.3.6.1.2.1.2.2.1", "ifIndex": "1.3.6.1.2.1.2.2.1.1", "ifDescr": "1.3.6.1.2.1.2.2.1.2", "ifType": "1.3.6.1.2.1.2.2.1.3", "ifMtu": "1.3.6.1.2.1.2.2.1.4", "ifSpeed": "1.3.6.1.2.1.2.2.1.5", "ifPhysAddress": "1.3.6.1.2.1.2.2.1.6", "ifAdminStatus": "1.3.6.1.2.1.2.2.1.7", "ifOperStatus": "1.3.6.1.2.1.2.2.1.8", "ifInOctets": "1.3.6.1.2.1.2.2.1.10", "ifOutOctets": "1.3.6.1.2.1.2.2.1.16",
	"ifName": "1.3.6.1.2.1.31.1.1.1.1", "ifHCInOctets": "1.3.6.1.2.1.31.1.1.1.6", "ifHCOutOctets": "1.3.6.1.2.1.31.1.1.1.10", "ifHighSpeed": "1.3.6.1.2.1.31.1.1.1.15", "ifAlias": "1.3.6.1.2.1.31.1.1.1.18", "snmpTrapOID": "1.3.6.1.6.3.1.1.4.1", "enterprises": "1.3.6.1.4.1", "iso": "1",
}

func ResolveOID(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 4096 || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid SNMP OID")
	}
	label := name
	module := ""
	if head, tail, ok := strings.Cut(label, "::"); ok {
		module = head
		label = tail
	}
	base, suffix, _ := strings.Cut(label, ".")
	standardModule := module == "" || module == "SNMPv2-MIB" || module == "SNMPv2-SMI" || module == "IF-MIB" || module == "RFC1213-MIB"
	if prefix, ok := standardOIDs[base]; ok && standardModule {
		name = prefix
		if suffix != "" {
			name += "." + suffix
		}
	}
	mibMu.Lock()
	defer mibMu.Unlock()
	mibOnce.Do(func() { C.proxy_snmp_init() })
	s := C.CString(name)
	defer C.free(unsafe.Pointer(s))
	out := C.proxy_snmp_oid(s)
	if out == nil {
		return "", fmt.Errorf("cannot resolve SNMP OID; check numeric form and installed MIBs")
	}
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out), nil
}

func FormatPDU(p gosnmp.SnmpPDU, whole bool) (string, error) {
	name, err := ResolveOID(p.Name)
	if err != nil {
		return "", err
	}
	var raw []byte
	var integer uint64
	var real float64
	switch v := p.Value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	case int:
		integer = uint64(v)
	case int64:
		integer = uint64(v)
	case uint:
		integer = uint64(v)
	case uint32:
		integer = uint64(v)
	case uint64:
		integer = v
	case float32:
		real = float64(v)
	case float64:
		real = v
	case nil:
	default:
		return "", fmt.Errorf("unsupported SNMP value representation")
	}
	if p.Type == gosnmp.IPAddress {
		ip := strings.Split(string(raw), ".")
		raw = nil
		for _, part := range ip {
			n, e := strconv.ParseUint(part, 10, 8)
			if e != nil {
				return "", e
			}
			raw = append(raw, byte(n))
		}
	}
	mibMu.Lock()
	defer mibMu.Unlock()
	mibOnce.Do(func() { C.proxy_snmp_init() })
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	data := C.CBytes(append(raw, 0))
	defer C.free(data)
	flag := 0
	if whole {
		flag = 1
	}
	out := C.proxy_snmp_format(cname, C.int(p.Type), data, C.size_t(len(raw)), C.uint64_t(integer), C.double(real), C.int(flag))
	if out == nil {
		return "", fmt.Errorf("cannot format SNMP value")
	}
	defer C.free(unsafe.Pointer(out))
	formatted := C.GoString(out)
	if whole && p.Type == gosnmp.OctetString {
		if prefix, value, ok := strings.Cut(formatted, " = STRING: "); ok && !strings.HasPrefix(value, "\"") {
			formatted = prefix + " = STRING: " + strconv.Quote(value)
		}
	}
	return formatted, nil
}
