package snmp

/*
#cgo pkg-config: netsnmp
#include <net-snmp/net-snmp-config.h>
#include <net-snmp/net-snmp-includes.h>
#include <stdlib.h>
#include <stdint.h>

static void proxy_snmp_init(int load_mibs) {
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_DISABLE_PERSISTENT_LOAD,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_DISABLE_PERSISTENT_SAVE,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_MIB_ERRORS,0);
 netsnmp_ds_set_int(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_MIB_WARNINGS,0);
 if(!load_mibs){
  register_mib_handlers();
  char no_modules[]="[snmp] mibs :";
  // init_mib() does not process the library's queued configuration.
  netsnmp_config_remember(no_modules);
  netsnmp_config_process_memories();
 }
 init_mib();
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_PRINT_NUMERIC_OIDS,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_PRINT_NUMERIC_ENUM,1);
 netsnmp_ds_set_boolean(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_NUMERIC_TIMETICKS,1);
 netsnmp_ds_set_int(NETSNMP_DS_LIBRARY_ID,NETSNMP_DS_LIB_OID_OUTPUT_FORMAT,NETSNMP_OID_OUTPUT_NUMERIC);
}
static char *proxy_snmp_oid(const char *name) {
 oid ids[MAX_OID_LEN];size_t n=MAX_OID_LEN;
 if(!snmp_parse_oid(name,ids,&n))return NULL;
 const size_t capacity=MAX_OID_LEN*21+1;
 char *out=calloc(capacity,1);
 if(!out)return NULL;
 size_t at=0;
 for(size_t i=0;i<n;i++){
  int written=snprintf(out+at,capacity-at,".%lu",(unsigned long)ids[i]);
  if(written<0||(size_t)written>=capacity-at){free(out);return NULL;}
  at+=(size_t)written;
 }
 return out;
}
static int proxy_snmp_has_hint(const char *name, int *leaf_depth) {
 *leaf_depth = 0;
 oid ids[MAX_OID_LEN];size_t n=MAX_OID_LEN;
 if(!snmp_parse_oid(name,ids,&n))return 0;
 struct tree *node=get_tree(ids,n,get_tree_head());
 if(!node)return 0;
 if(!node->child_list){
  int depth=0;
  for(struct tree *p=node;p;p=p->parent)depth++;
  *leaf_depth=depth;
 }
 return node->hint != NULL;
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
 size_t cap=512;char *out=malloc(cap);
 if(!out){snmp_free_varbind(var);return NULL;}
 int result;
 for(;;){
  result=whole?snprint_variable(out,cap,ids,n,var):snprint_value(out,cap,ids,n,var);
  if(result>=0||cap==262144)break;
  cap*=2;
  char *next=realloc(out,cap);
  if(!next)break;
  out=next;
 }
 snmp_free_varbind(var);if(result<0){free(out);return NULL;}return out;
}
*/
import "C"

import (
	"container/list"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/gosnmp/gosnmp"
)

var mibMu sync.Mutex
var mibOnce sync.Once
var mibsEnabled = strings.Trim(os.Getenv("MIBS"), ": ") != ""
var displayHints oidCache[bool]
var leafDisplayHints oidCache[bool]
var symbolicOIDs oidCache[string]
var errUnresolvedOID = errors.New("cannot resolve SNMP OID; check numeric form and installed MIBs")

func initNetSNMP() {
	mibOnce.Do(func() {
		load := C.int(0)
		if mibsEnabled {
			load = 1
		}
		C.proxy_snmp_init(load)
	})
}

// The MIB set is fixed at process startup. Cache negative lookups as well.
type oidCache[V any] struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

type oidEntry[V any] struct {
	name  string
	value V
}

func (c *oidCache[V]) get(name string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[name]; e != nil {
		c.order.MoveToFront(e)
		return e.Value.(oidEntry[V]).value, true
	}
	var zero V
	return zero, false
}

func (c *oidCache[V]) put(name string, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	if c.entries[name] != nil {
		return
	}
	if c.order.Len() >= 4096 {
		old := c.order.Remove(c.order.Back()).(oidEntry[V])
		delete(c.entries, old.name)
	}
	name = strings.Clone(name)
	c.entries[name] = c.order.PushFront(oidEntry[V]{name, value})
}

func hasDisplayHint(name string) bool {
	if !mibsEnabled {
		return false
	}
	resolved, err := ResolveOID(name)
	if err != nil {
		return false
	}
	if hint, ok := displayHints.get(resolved); ok {
		return hint
	}
	for prefix := resolved; prefix != ""; {
		if hint, ok := leafDisplayHints.get(prefix); ok {
			return hint
		}
		dot := strings.LastIndexByte(prefix, '.')
		if dot <= 0 {
			break
		}
		prefix = prefix[:dot]
	}
	mibMu.Lock()
	defer mibMu.Unlock()
	initNetSNMP()
	s := C.CString(resolved)
	defer C.free(unsafe.Pointer(s))
	var leafDepth C.int
	hint := C.proxy_snmp_has_hint(s, &leafDepth) != 0
	if leafDepth > 0 {
		if col, ok := oidPrefixArcs(resolved, int(leafDepth)); ok {
			leafDisplayHints.put(col, hint)
			displayHints.put(resolved, hint)
			return hint
		}
	}
	displayHints.put(resolved, hint)
	return hint
}

func oidPrefixArcs(oid string, arcs int) (string, bool) {
	if arcs <= 0 || len(oid) == 0 || oid[0] != '.' {
		return "", false
	}
	seen := 0
	for i := 1; i < len(oid); i++ {
		if oid[i] == '.' {
			seen++
			if seen == arcs {
				return oid[:i], true
			}
		}
	}
	if seen+1 == arcs {
		return oid, true
	}
	return "", false
}

// Standard aliases also work on distributions that omit IETF MIB text files.
var standardOIDs = map[string]string{
	"sysDescr": "1.3.6.1.2.1.1.1", "sysObjectID": "1.3.6.1.2.1.1.2", "sysUpTime": "1.3.6.1.2.1.1.3", "sysContact": "1.3.6.1.2.1.1.4", "sysName": "1.3.6.1.2.1.1.5", "sysLocation": "1.3.6.1.2.1.1.6", "sysServices": "1.3.6.1.2.1.1.7",
	"ifNumber": "1.3.6.1.2.1.2.1", "ifTable": "1.3.6.1.2.1.2.2", "ifEntry": "1.3.6.1.2.1.2.2.1", "ifIndex": "1.3.6.1.2.1.2.2.1.1", "ifDescr": "1.3.6.1.2.1.2.2.1.2", "ifType": "1.3.6.1.2.1.2.2.1.3", "ifMtu": "1.3.6.1.2.1.2.2.1.4", "ifSpeed": "1.3.6.1.2.1.2.2.1.5", "ifPhysAddress": "1.3.6.1.2.1.2.2.1.6", "ifAdminStatus": "1.3.6.1.2.1.2.2.1.7", "ifOperStatus": "1.3.6.1.2.1.2.2.1.8", "ifInOctets": "1.3.6.1.2.1.2.2.1.10", "ifOutOctets": "1.3.6.1.2.1.2.2.1.16",
	"ifName": "1.3.6.1.2.1.31.1.1.1.1", "ifHCInOctets": "1.3.6.1.2.1.31.1.1.1.6", "ifHCOutOctets": "1.3.6.1.2.1.31.1.1.1.10", "ifHighSpeed": "1.3.6.1.2.1.31.1.1.1.15", "ifAlias": "1.3.6.1.2.1.31.1.1.1.18", "snmpTrapOID": "1.3.6.1.6.3.1.1.4.1", "enterprises": "1.3.6.1.4.1", "iso": "1",
}

func ResolveOID(name string) (string, error) {
	return resolveOID(name, true)
}

func resolveOID(name string, lookupMIB bool) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 4096 || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid SNMP OID")
	}
	if value, ok := numericOID(name); ok {
		return value, nil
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
		if value, ok := numericOID(name); ok {
			return value, nil
		}
	}
	if !lookupMIB {
		// Net-SNMP still parses quoted indexes on numeric roots without MIBs.
		root, _, quoted := strings.Cut(name, ".\"")
		if !quoted {
			root, _, quoted = strings.Cut(name, ".'")
		}
		if _, ok := numericOID(root); !quoted || !ok {
			return "", errUnresolvedOID
		}
	}
	if value, ok := symbolicOIDs.get(name); ok {
		if value == "" {
			return "", errUnresolvedOID
		}
		return value, nil
	}
	mibMu.Lock()
	defer mibMu.Unlock()
	initNetSNMP()
	s := C.CString(name)
	defer C.free(unsafe.Pointer(s))
	out := C.proxy_snmp_oid(s)
	if out == nil {
		symbolicOIDs.put(name, "")
		return "", errUnresolvedOID
	}
	defer C.free(unsafe.Pointer(out))
	value := C.GoString(out)
	symbolicOIDs.put(name, value)
	return value, nil
}

func numericOID(name string) (string, bool) {
	remaining := strings.TrimPrefix(name, ".")
	if len(remaining) == 0 || remaining[0] < '0' || remaining[0] > '9' {
		return "", false
	}
	var out strings.Builder
	for count := 1; ; count++ {
		arc, tail, more := strings.Cut(remaining, ".")
		value, err := strconv.ParseUint(arc, 10, 32)
		if err != nil || count > 128 {
			return "", false
		}
		if out.Cap() == 0 && len(arc) > 1 && arc[0] == '0' {
			out.Grow(len(name) + 1)
			if name[0] != '.' && count > 1 {
				out.WriteByte('.')
			}
			prefixLen := len(name) - len(remaining)
			if prefixLen > 0 {
				out.WriteString(name[:prefixLen-1])
			}
		}
		if out.Cap() != 0 {
			out.WriteByte('.')
			var digits [10]byte
			out.Write(strconv.AppendUint(digits[:0], value, 10))
		}
		if !more {
			switch {
			case out.Cap() != 0:
				return out.String(), true
			case name[0] == '.':
				return name, true
			default:
				return "." + name, true
			}
		}
		remaining = tail
	}
}

func FormatPDU(p gosnmp.SnmpPDU, whole bool) (string, error) {
	return formatPDU(p, whole, !mibsEnabled)
}

func formatPDU(p gosnmp.SnmpPDU, whole, fast bool) (string, error) {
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
	if fast {
		if text, ok := formatNumericPDU(name, p.Type, raw, integer, real, whole); ok {
			return text, nil
		}
	}
	if p.Type == gosnmp.IPAddress {
		ip := strings.Split(string(raw), ".")
		if len(ip) != 4 {
			return "", fmt.Errorf("invalid SNMP IPv4 address")
		}
		raw = make([]byte, 0, 4)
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
	initNetSNMP()
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var data unsafe.Pointer
	if p.Type == gosnmp.ObjectIdentifier {
		data = unsafe.Pointer(C.CString(string(raw)))
	} else {
		data = C.CBytes(raw)
	}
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
		if prefix, value, ok := strings.Cut(formatted, " = STRING: "); ok {
			// Net-SNMP omits outer quotes when a MIB DISPLAY-HINT formats the
			// string. Match ParseWalk escaping (\ and " only, preserving newlines).
			unquoted := !strings.HasPrefix(value, "\"")
			if !unquoted && mibsEnabled {
				var leafDepth C.int
				unquoted = C.proxy_snmp_has_hint(cname, &leafDepth) != 0
			}
			if unquoted {
				formatted = prefix + " = STRING: " + quoteWalkString(value)
			}
		}
	}
	return formatted, nil
}

func quoteWalkString(value string) string {
	var text strings.Builder
	text.Grow(len(value) + 2)
	text.WriteByte('"')
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b == '\\' || b == '"' {
			text.WriteByte('\\')
		}
		text.WriteByte(b)
	}
	text.WriteByte('"')
	return text.String()
}

// formatNumericPDU matches the default Net-SNMP rendering for numeric walks.
// The native formatter handles MIB display hints and uncommon representations.
func formatNumericPDU(name string, kind gosnmp.Asn1BER, raw []byte, number uint64, real float64, whole bool) (string, bool) {
	prefix := ""
	if whole {
		prefix = name + " = "
	}
	switch kind {
	case gosnmp.Integer:
		value := int64(number)
		if value > math.MaxUint32 {
			value = int64(uint32(value))
		}
		return prefix + "INTEGER: " + strconv.FormatInt(value, 10), true
	case gosnmp.Gauge32:
		return prefix + "Gauge32: " + strconv.FormatUint(uint64(uint32(number)), 10), true
	case gosnmp.Counter32:
		return prefix + "Counter32: " + strconv.FormatUint(uint64(uint32(number)), 10), true
	case gosnmp.Counter64:
		return prefix + "Counter64: " + strconv.FormatUint(number, 10), true
	case gosnmp.TimeTicks, gosnmp.Uinteger32:
		return prefix + strconv.FormatUint(uint64(uint32(number)), 10), true
	case gosnmp.ObjectIdentifier:
		if oid, ok := numericOID(string(raw)); ok {
			return prefix + "OID: " + oid, true
		}
	case gosnmp.IPAddress:
		if addr, err := netip.ParseAddr(string(raw)); err == nil && addr.Is4() {
			return prefix + "IpAddress: " + string(raw), true
		}
	case gosnmp.Null:
		return prefix + "NULL", true
	case gosnmp.NoSuchObject:
		return prefix + "No Such Object available on this agent at this OID", true
	case gosnmp.NoSuchInstance:
		return prefix + "No Such Instance currently exists at this OID", true
	case gosnmp.EndOfMibView:
		return prefix + "No more variables left in this MIB View (It is past the end of the MIB tree)", true
	case gosnmp.OpaqueFloat, gosnmp.OpaqueDouble:
		// Net-SNMP's sprint_realloc_double emits "Opaque: Float: " for both float and double.
		if kind == gosnmp.OpaqueFloat {
			real = float64(float32(real))
		}
		if math.IsNaN(real) || math.Abs(real) >= 1e119 {
			return "", false
		}
		return prefix + "Opaque: Float: " + strconv.FormatFloat(real, 'f', 6, 64), true
	case gosnmp.OctetString, gosnmp.Opaque:
		// Leave unusually large values to the native formatter's buffer limit.
		if len(raw) > 64<<10 {
			return "", false
		}
		if kind == gosnmp.Opaque {
			return formatHex(prefix+"OPAQUE: ", raw), true
		}
		if len(raw) == 0 {
			return prefix + `""`, true
		}
		for _, b := range raw {
			if (b < 32 || b >= 127) && (b < '\t' || b > '\r') {
				return formatHex(prefix+"Hex-STRING: ", raw), true
			}
		}
		var text strings.Builder
		text.Grow(len(prefix) + len("STRING: ") + len(raw) + 2)
		text.WriteString(prefix)
		text.WriteString("STRING: \"")
		for _, b := range raw {
			if b == '\\' || b == '"' {
				text.WriteByte('\\')
			}
			text.WriteByte(b)
		}
		text.WriteByte('"')
		return text.String(), true
	}
	return "", false
}

func formatHex(prefix string, raw []byte) string {
	const digits = "0123456789ABCDEF"
	var text strings.Builder
	text.Grow(len(prefix) + 3*len(raw))
	text.WriteString(prefix)
	for _, b := range raw {
		text.WriteByte(digits[b>>4])
		text.WriteByte(digits[b&15])
		text.WriteByte(' ')
	}
	return text.String()
}
