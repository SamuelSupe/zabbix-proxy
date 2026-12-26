package snmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

var authProtocols = map[string]gosnmp.SnmpV3AuthProtocol{"MD5": gosnmp.MD5, "SHA1": gosnmp.SHA, "SHA224": gosnmp.SHA224, "SHA256": gosnmp.SHA256, "SHA384": gosnmp.SHA384, "SHA512": gosnmp.SHA512}
var privProtocols = map[string]gosnmp.SnmpV3PrivProtocol{"DES": gosnmp.DES, "AES128": gosnmp.AES, "AES192": gosnmp.AES192, "AES256": gosnmp.AES256, "AES192C": gosnmp.AES192C, "AES256C": gosnmp.AES256C}

func init() {
	gosnmp.PasswordCaching(false)
}

func Security(s config.SNMPInterface) (*gosnmp.UsmSecurityParameters, gosnmp.SnmpV3MsgFlags, error) {
	_, auth, priv, err := s.Credentials()
	if err != nil {
		return nil, 0, err
	}
	u := &gosnmp.UsmSecurityParameters{UserName: s.SecurityName}
	level := s.SecurityLevel
	if level == "" {
		level = "noAuthNoPriv"
	}
	switch level {
	case "noAuthNoPriv":
		return u, gosnmp.NoAuthNoPriv, nil
	case "authNoPriv", "authPriv":
		authProto, ok := authProtocols[s.AuthProtocol]
		if !ok {
			return nil, 0, fmt.Errorf("unsupported SNMPv3 authentication protocol %q", s.AuthProtocol)
		}
		if len(auth) < 8 {
			return nil, 0, fmt.Errorf("SNMPv3 authentication passphrase must contain at least 8 bytes")
		}
		u.AuthenticationProtocol = authProto
		u.AuthenticationPassphrase = auth
		flags := gosnmp.AuthNoPriv
		if level == "authPriv" {
			privProto, ok := privProtocols[s.PrivProtocol]
			if !ok {
				return nil, 0, fmt.Errorf("unsupported SNMPv3 privacy protocol %q", s.PrivProtocol)
			}
			if len(priv) < 8 {
				return nil, 0, fmt.Errorf("SNMPv3 privacy passphrase must contain at least 8 bytes")
			}
			u.PrivacyProtocol = privProto
			u.PrivacyPassphrase = priv
			flags = gosnmp.AuthPriv
		}
		return u, flags, nil
	default:
		return nil, 0, fmt.Errorf("unsupported SNMPv3 security level %q", s.SecurityLevel)
	}
}

func Client(ctx context.Context, s config.SNMPInterface, timeout string) (*gosnmp.GoSNMP, error) {
	host, port, err := net.SplitHostPort(s.Address)
	if err != nil {
		return nil, fmt.Errorf("invalid SNMP address")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return nil, fmt.Errorf("invalid SNMP port")
	}
	if s.MaxRepetitions < 0 {
		return nil, fmt.Errorf("invalid SNMP max_repetitions")
	}
	duration, err := config.Duration(timeout)
	if err != nil {
		return nil, err
	}
	community, _, _, err := s.Credentials()
	if err != nil {
		return nil, err
	}
	x := &gosnmp.GoSNMP{Target: host, Port: uint16(n), Transport: s.Transport, Community: community, Context: ctx, Timeout: duration, Retries: 1, MaxOids: 128, MaxRepetitions: uint32(s.MaxRepetitions), Version: gosnmp.Version2c, ContextName: s.ContextName}
	if s.Retries != nil {
		x.Retries = *s.Retries
	}
	if s.Version == "1" {
		x.Version = gosnmp.Version1
	}
	if s.Version == "3" {
		x.Version = gosnmp.Version3
		x.SecurityModel = gosnmp.UserSecurityModel
		x.SecurityParameters, x.MsgFlags, err = Security(s)
	}
	return x, err
}

type Result struct {
	Value     string
	Err       error
	Reachable bool
}

func Collect(ctx context.Context, h config.Host, items []config.Item, maxBytes int) []Result {
	return (*Collector)(nil).Collect(ctx, h, items, maxBytes)
}

func (c *Collector) Collect(ctx context.Context, h config.Host, items []config.Item, maxBytes int) []Result {
	out := make([]Result, len(items))
	if len(items) == 0 {
		return out
	}
	fail := func(err error) {
		for i := range out {
			out[i].Err = err
		}
	}
	s, err := config.SNMPForItem(h, items[0])
	if err != nil {
		fail(err)
		return out
	}
	specs := make([]Spec, len(items))
	var oids []string
	for i, it := range items {
		specs[i], err = ParseSpec(it.SNMPOID)
		if err != nil {
			fail(err)
			return out
		}
		if len(items) > 1 && specs[i].Kind != "scalar" {
			fail(fmt.Errorf("only scalar SNMP OIDs can be combined"))
			return out
		}
		oids = append(oids, specs[i].OIDs[0])
	}
	x, err := Client(ctx, s, items[0].Timeout)
	if err != nil {
		fail(err)
		return out
	}
	// Bound the entire operation, including walks, retries and split requests.
	ctx, cancel := context.WithTimeout(ctx, max(30*time.Second, min(x.Timeout, 12*time.Second)*10))
	defer cancel()
	x.Context = ctx
	var identity [32]byte
	if c != nil {
		if x.Version == gosnmp.Version3 {
			identity = sessionIdentity(x)
			x = c.borrow(x, identity)
		} else {
			c.PruneIdle()
		}
	}
	if x.Conn == nil {
		if err := x.Connect(); err != nil || x.Conn == nil {
			x.Close()
			fail(fmt.Errorf("SNMP connection failed"))
			return out
		}
	}
	healthy := true
	finish := watchSession(x)
	defer func() {
		if finish() && healthy && ctx.Err() == nil && x.Conn != nil && c != nil && x.Version == gosnmp.Version3 && out[0].Reachable {
			c.release(x, identity)
		} else {
			x.Close()
		}
	}()
	if len(items) > 1 {
		healthy = getMany(x, oids, out, 0)
		return out
	}
	spec := specs[0]
	switch spec.Kind {
	case "scalar", "get":
		healthy = getMany(x, spec.OIDs, out, 0)
	case "index":
		rows, e := walk(x, spec.IndexOID, maxBytes, config.Active(s.Combined))
		if e != nil {
			healthy = e != errWalkTransport
			out[0].Err = e
			return out
		}
		out[0].Reachable = true
		found := ""
		for _, row := range rows {
			v, e := PlainValue(row)
			if e != nil {
				out[0].Err = e
				return out
			}
			if v == spec.IndexValue {
				found = spec.OIDs[0] + strings.TrimPrefix(row.Name, spec.IndexOID)
				break
			}
		}
		if found == "" {
			out[0].Err = fmt.Errorf("SNMP dynamic index value not found")
			return out
		}
		healthy = getMany(x, []string{found}, out, 0)
	case "walk":
		var text strings.Builder
		appendWalkPDU := func(pdu gosnmp.SnmpPDU) error {
			line, err := FormatPDU(pdu, true)
			if err != nil {
				return err
			}
			if len(line)+1 > maxBytes-text.Len() {
				return fmt.Errorf("SNMP walk exceeds configured frame limit")
			}
			text.WriteString(line)
			text.WriteByte('\n')
			return nil
		}
		totalRows := 0
		for _, oid := range spec.OIDs {
			var err error
			if strings.HasSuffix(oid, ".0") {
				var scalar *gosnmp.SnmpPDU
				scalar, err = readWalkScalar(x, oid)
				if err == nil && scalar != nil {
					if totalRows >= maxWalkRows {
						err = errWalkBudget
					} else if err = appendWalkPDU(*scalar); err == nil {
						totalRows++
						out[0].Reachable = true
						continue
					}
				}
			}
			if err == nil {
				walkRows := 0
				_, err = walkPDUsBounded(x, oid, oid, "", maxBytes-text.Len(), maxWalkRows-totalRows, config.Active(s.Combined), func(row gosnmp.SnmpPDU) (int, error) {
					before := text.Len()
					if err := appendWalkPDU(row); err != nil {
						return 0, err
					}
					walkRows++
					totalRows++
					return text.Len() - before, nil
				})
				if err == nil && walkRows == 0 && !strings.HasSuffix(oid, ".0") {
					var scalar *gosnmp.SnmpPDU
					scalar, err = readWalkScalar(x, oid)
					if err == nil && scalar != nil {
						if totalRows >= maxWalkRows {
							err = errWalkBudget
						} else if err = appendWalkPDU(*scalar); err == nil {
							totalRows++
						}
					}
				}
			}
			if err != nil {
				healthy = err != errWalkTransport
				out[0].Err = err
				return out
			}
			out[0].Reachable = true
		}
		out[0].Value = strings.TrimSuffix(text.String(), "\n")
	case "discovery":
		objects := map[string]map[string]string{}
		remaining := maxBytes
		totalRows := 0
		for i, oid := range spec.OIDs {
			size, err := walkPDUsBounded(x, oid, oid, "", remaining, maxWalkRows-totalRows, config.Active(s.Combined), func(row gosnmp.SnmpPDU) (int, error) {
				index := strings.TrimPrefix(strings.TrimPrefix(row.Name, oid), ".")
				v, err := PlainValue(row)
				if err != nil {
					return 0, err
				}
				if objects[index] == nil {
					objects[index] = map[string]string{"{#SNMPINDEX}": index}
				}
				objects[index][spec.Fields[i]] = v
				totalRows++
				return len(index) + len(v) + len(spec.Fields[i]) + 1, nil
			})
			if err != nil {
				healthy = err != errWalkTransport
				out[0].Err = err
				return out
			}
			remaining -= size
			out[0].Reachable = true
		}
		keys := make([]string, 0, len(objects))
		for index := range objects {
			keys = append(keys, index)
		}
		sort.Strings(keys)
		rows := make([]map[string]string, 0, len(keys))
		for _, key := range keys {
			rows = append(rows, objects[key])
		}
		body, _ := json.Marshal(rows)
		if len(body) > maxBytes {
			out[0].Err = fmt.Errorf("SNMP discovery exceeds configured frame limit")
		} else {
			out[0].Value = string(body)
		}
	}
	return out
}

var (
	errWalkTransport = errors.New("SNMP walk transport/authentication failed")
	errWalkBudget    = errors.New("SNMP walk exceeds configured frame/row limit")
	errGetTransport  = errors.New("SNMP request timed out or transport/authentication failed")
)

const maxWalkRows = 100000

func readWalkScalar(x *gosnmp.GoSNMP, oid string) (*gosnmp.SnmpPDU, error) {
	response, err := x.Get([]string{oid})
	if err != nil || response.PDUType != gosnmp.GetResponse {
		return nil, errWalkTransport
	}
	if response.Error == gosnmp.NoSuchName {
		return nil, nil
	}
	if response.Error != gosnmp.NoError {
		return nil, fmt.Errorf("SNMP walk protocol error: %s", response.Error)
	}
	for _, value := range response.Variables {
		value.Name = "." + strings.TrimPrefix(value.Name, ".")
		if value.Name == oid && value.Type != gosnmp.NoSuchObject && value.Type != gosnmp.NoSuchInstance && value.Type != gosnmp.EndOfMibView {
			return &value, nil
		}
	}
	return nil, nil
}

func getMany(x *gosnmp.GoSNMP, oids []string, out []Result, depth int) bool {
	transportFailure := func(skipped []Result) bool {
		for i := range skipped {
			skipped[i].Err = errGetTransport
		}
		return false
	}
	if x.Context.Err() != nil || x.Conn == nil {
		return transportFailure(out)
	}
	maxOids := x.MaxOids
	if maxOids <= 0 {
		maxOids = 128
	}
	if len(oids) > maxOids {
		for start := 0; start < len(oids); start += maxOids {
			end := min(start+maxOids, len(oids))
			if !getMany(x, oids[start:end], out[start:end], depth) {
				return transportFailure(out[end:])
			}
		}
		return true
	}
	response, err := x.Get(oids)
	if err != nil || response.PDUType != gosnmp.GetResponse {
		return transportFailure(out)
	}
	switch response.Error {
	case gosnmp.TooBig:
		if len(oids) > 1 && depth < 8 {
			mid := len(oids) / 2
			if !getMany(x, oids[:mid], out[:mid], depth+1) {
				return transportFailure(out[mid:])
			}
			return getMany(x, oids[mid:], out[mid:], depth+1)
		}
		for i := range out {
			out[i] = Result{Reachable: true, Err: errors.New("SNMP response too big")}
		}
		return true
	case gosnmp.NoSuchName:
		bad := int(response.ErrorIndex) - 1
		if len(oids) > 1 && bad >= 0 && bad < len(oids) {
			out[bad] = Result{Reachable: true, Err: errors.New("SNMP no such object or instance")}
			if bad > 0 && !getMany(x, oids[:bad], out[:bad], depth+1) {
				return transportFailure(out[bad+1:])
			}
			if bad+1 < len(oids) {
				return getMany(x, oids[bad+1:], out[bad+1:], depth+1)
			}
			return true
		}
	}
	values := map[string]gosnmp.SnmpPDU{}
	for _, v := range response.Variables {
		values["."+strings.TrimPrefix(v.Name, ".")] = v
	}
	for i, oid := range oids {
		out[i].Reachable = true
		if response.Error != gosnmp.NoError {
			out[i].Err = fmt.Errorf("SNMP protocol error: %s", response.Error)
			continue
		}
		v, ok := values[oid]
		if !ok {
			out[i].Err = fmt.Errorf("SNMP response did not contain requested OID")
			continue
		}
		out[i].Value, out[i].Err = PlainValue(v)
	}
	return true
}

func PlainValue(p gosnmp.SnmpPDU) (string, error) {
	switch p.Type {
	case gosnmp.NoSuchObject, gosnmp.NoSuchInstance, gosnmp.EndOfMibView:
		return "", fmt.Errorf("SNMP no such object or instance")
	case gosnmp.Integer:
		return strconv.FormatInt(gosnmp.ToBigInt(p.Value).Int64(), 10), nil
	case gosnmp.Counter32, gosnmp.Gauge32, gosnmp.TimeTicks, gosnmp.Counter64, gosnmp.Uinteger32:
		return gosnmp.ToBigInt(p.Value).String(), nil
	case gosnmp.OpaqueFloat, gosnmp.OpaqueDouble:
		return fmt.Sprint(p.Value), nil
	case gosnmp.OctetString:
		if b, ok := p.Value.([]byte); ok {
			if len(b) == 0 {
				return "", nil
			}
			if !hasDisplayHint(p.Name) && utf8.Valid(b) {
				printable := true
				for _, c := range b {
					if (c < 32 && (c < '\t' || c > '\r')) || c == 0x7f {
						printable = false
						break
					}
				}
				if printable {
					return string(b), nil
				}
			}
		}
	case gosnmp.Null:
		return "", fmt.Errorf("SNMP NULL is not a collected value")
	}
	formatted, err := FormatPDU(p, false)
	if err != nil {
		return "", err
	}
	if _, tail, ok := strings.Cut(formatted, ": "); ok {
		formatted = tail
	}
	return strings.TrimRight(formatted, " \r\n"), nil
}

func walk(x *gosnmp.GoSNMP, root string, maxBytes int, bulk bool) ([]gosnmp.SnmpPDU, error) {
	rows, _, err := collectWalk(x, root, root, "", maxBytes, bulk, inventoryPDUSize)
	return rows, err
}

func collectWalk(x *gosnmp.GoSNMP, root, cursor, end string, maxBytes int, bulk bool, size func(gosnmp.SnmpPDU) (int, error)) ([]gosnmp.SnmpPDU, int, error) {
	var rows []gosnmp.SnmpPDU
	n, err := walkPDUs(x, root, cursor, end, maxBytes, bulk, func(p gosnmp.SnmpPDU) (int, error) {
		n, err := size(p)
		if err == nil {
			// TCP response values can point into gosnmp's reusable receive buffer.
			if data, ok := p.Value.([]byte); ok {
				p.Value = slices.Clone(data)
			}
			rows = append(rows, p)
		}
		return n, err
	})
	if err != nil {
		return nil, 0, err
	}
	return rows, n, nil
}

// end bounds a table walk to the columns the caller uses. An empty end walks
// the whole subtree, as required by Zabbix walk and discovery items.
func walkPDUs(x *gosnmp.GoSNMP, root, cursor, end string, maxBytes int, bulk bool, size func(gosnmp.SnmpPDU) (int, error)) (int, error) {
	return walkPDUsBounded(x, root, cursor, end, maxBytes, maxWalkRows, bulk, size)
}

func walkPDUsBounded(x *gosnmp.GoSNMP, root, cursor, end string, maxBytes, maxRows int, bulk bool, size func(gosnmp.SnmpPDU) (int, error)) (int, error) {
	rows := 0
	bytes := 0
	reps := x.MaxRepetitions
	bulk = bulk && x.Version != gosnmp.Version1
	for {
		var response *gosnmp.SnmpPacket
		var err error
		if bulk {
			response, err = x.GetBulk([]string{cursor}, 0, reps)
		} else {
			response, err = x.GetNext([]string{cursor})
		}
		if err != nil || response.PDUType != gosnmp.GetResponse {
			return 0, errWalkTransport
		}
		if response.Error == gosnmp.TooBig {
			if bulk && reps > 1 {
				reps = (reps + 1) / 2
				continue
			}
			if bulk {
				bulk = false
				continue
			}
			return 0, fmt.Errorf("SNMP walk response too big")
		}
		if response.Error == gosnmp.NoSuchName {
			return bytes, nil
		}
		if response.Error != gosnmp.NoError {
			return 0, fmt.Errorf("SNMP walk protocol error: %s", response.Error)
		}
		if len(response.Variables) == 0 {
			if bulk {
				bulk = false
				continue
			}
			return bytes, nil
		}
		for _, v := range response.Variables {
			v.Name = "." + strings.TrimPrefix(v.Name, ".")
			if v.Type == gosnmp.EndOfMibView || v.Type == gosnmp.NoSuchObject || v.Type == gosnmp.NoSuchInstance {
				return bytes, nil
			}
			if compareOIDs(v.Name, cursor) <= 0 {
				return 0, fmt.Errorf("SNMP walk returned non-increasing OIDs")
			}
			if !strings.HasPrefix(v.Name, root+".") || end != "" && compareOIDs(v.Name, end) >= 0 {
				return bytes, nil
			}
			if rows >= maxRows {
				return 0, errWalkBudget
			}
			cursor = v.Name
			n, e := size(v)
			if e != nil {
				return 0, e
			}
			bytes += n
			if bytes > maxBytes {
				return 0, errWalkBudget
			}
			rows++
		}
	}
}

func compareOIDs(a, b string) int {
	a, b = strings.TrimPrefix(a, "."), strings.TrimPrefix(b, ".")
	for {
		x, nextA, moreA := strings.Cut(a, ".")
		y, nextB, moreB := strings.Cut(b, ".")
		aa, bb := oidArc(x), oidArc(y)
		if aa < bb || aa == bb && !moreA && moreB {
			return -1
		}
		if aa > bb || !moreB && moreA {
			return 1
		}
		if !moreA {
			return 0
		}
		a, b = nextA, nextB
	}
}

func oidArc(s string) uint64 {
	var value uint64
	for i := 0; i < len(s); i++ {
		digit := uint64(s[i] - '0')
		if digit > 9 {
			return 0
		}
		if value > (^uint64(0)-digit)/10 {
			return ^uint64(0)
		}
		value = value*10 + digit
	}
	return value
}
