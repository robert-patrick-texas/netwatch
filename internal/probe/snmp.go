package probe

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gosnmp/gosnmp"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// uptimeOID is sysUpTime.0, which every agent has.
const uptimeOID = "1.3.6.1.2.1.1.3.0"

// SNMPProbe reads one value from an SNMP agent over UDP.
type SNMPProbe struct{}

func NewSNMPProbe() *SNMPProbe { return &SNMPProbe{} }

func (p *SNMPProbe) Type() domain.CheckType { return domain.CheckSNMP }

func (p *SNMPProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{MonitorID: spec.MonitorID, StartedAt: time.Now().UTC(), Sent: 1}
	end := func(outcome domain.Outcome, message string) (domain.Observation, error) {
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		obs.Outcome, obs.Message = outcome, message
		if outcome == domain.OutcomeTimeout {
			obs.Timeouts = 1
		}
		return obs, nil
	}
	client, oid, err := snmpClient(spec.Params)
	if err != nil {
		return end(domain.OutcomeError, err.Error())
	}
	host, port, err := snmpAddr(spec.Target)
	if err != nil {
		return end(domain.OutcomeError, err.Error())
	}
	ip, err := resolveIP(ctx, host, spec.IPFamily)
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			return end(domain.OutcomeTimeout, err.Error())
		}
		return end(domain.OutcomeFail, err.Error())
	}
	obs.ResolvedIP = ip.String()

	client.Target, client.Port, client.Context = ip.String(), port, ctx
	// The latency is that of the last request and its answer. SNMPv3 asks for
	// the agent's identity and clock first, in requests of their own.
	var sent time.Time
	var rtt time.Duration
	client.OnSent = func(*gosnmp.GoSNMP) { sent = time.Now() }
	client.OnRecv = func(*gosnmp.GoSNMP) { rtt = time.Since(sent) }
	late := func(err error) bool {
		deadline, ok := ctx.Deadline()
		return ctx.Err() != nil || ok && !time.Now().Before(deadline) || err != nil && isTimeout(err)
	}
	if err := client.Connect(); late(err) {
		return end(domain.OutcomeTimeout, "")
	} else if err != nil {
		return end(domain.OutcomeError, err.Error())
	}
	defer client.Close()
	// The library sees a canceled ctx only between requests. client.Close would
	// also change client.Conn, which the library reads with no lock.
	conn := client.Conn
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	answer, err := client.Get([]string{oid})
	if late(err) {
		// An agent does not answer a wrong community or encryption, so say so.
		return end(domain.OutcomeTimeout, "no answer: check the address, the version and the community, or the user, the encryption and the context")
	}
	if err != nil {
		return end(domain.OutcomeFail, snmpError(err))
	}
	if answer.PDUType != gosnmp.GetResponse || answer.RequestID == 0 {
		// The library returns a second error report of SNMPv3 as if it were an answer.
		return end(domain.OutcomeFail, "the agent answers with an error report, not with a value: its clock or its engine ID can be wrong")
	}
	if answer.Error != gosnmp.NoError {
		return end(domain.OutcomeFail, fmt.Sprintf("the agent answers %s for %s", answer.Error, oid))
	}
	if len(answer.Variables) == 0 {
		return end(domain.OutcomeFail, "the agent has no value for "+oid)
	}
	if got := strings.TrimPrefix(answer.Variables[0].Name, "."); got != oid {
		return end(domain.OutcomeFail, fmt.Sprintf("the agent answers for another OID, %s, not for %s", got, oid))
	}
	value, ok := snmpValue(answer.Variables[0])
	if !ok {
		return end(domain.OutcomeFail, "the agent has no value for "+oid)
	}
	if expect := expected(spec.Params["expect"]); expect != "" && value != expect {
		return end(domain.OutcomeFail, fmt.Sprintf("%s = %s, expected %s", oid, value, expect))
	}
	obs.OK = 1
	obs.RTTsNs = []int64{rtt.Nanoseconds()}
	return end(domain.OutcomeOK, oid+" = "+value)
}

// snmpError says what failed, for every reader. It never repeats an error of the
// library as it is: some print the packet, which holds the community.
func snmpError(err error) string {
	var network *net.OpError
	switch {
	case errors.As(err, &network):
		return network.Error()
	case errors.Is(err, gosnmp.ErrUnknownUsername), errors.Is(err, gosnmp.ErrWrongDigest), errors.Is(err, gosnmp.ErrUnknownSecurityLevel),
		errors.Is(err, gosnmp.ErrDecryption), strings.Contains(err.Error(), "not authentic"):
		// The agent cannot sign such a refusal, so the library does not say which it is.
		return "the agent refuses the user, the authentication password or the encryption"
	default:
		return "the answer of the agent cannot be read"
	}
}

// snmpAddr splits a target such as router1, 192.0.2.1:1161 or 2001:db8::1.
func snmpAddr(target string) (host string, port uint16, err error) {
	host, p, err := net.SplitHostPort(netutil.JoinHostPort(target, "161"))
	n, perr := strconv.ParseUint(p, 10, 16)
	if err != nil || perr != nil || host == "" || n == 0 {
		return "", 0, domain.Invalidf("the target %q is not a host, or a host and a port", target)
	}
	return host, uint16(n), nil
}

// CheckSNMP refuses a target and parameters that no SNMP check can use.
func CheckSNMP(target string, params map[string]string) error {
	if _, _, err := snmpAddr(target); err != nil {
		return err
	}
	_, _, err := snmpClient(params)
	return err
}

// parseOID returns an OID such as .1.3.6.1.2.1.1.3.0 the way an answer names it.
func parseOID(s string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "."), ".")
	bad := len(parts) < 2 || len(parts) > 128
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		bad = bad || err != nil || i == 0 && n > 2 || i == 1 && parts[0] != "2" && n > 39
		parts[i] = strconv.FormatUint(n, 10)
	}
	if bad {
		return "", domain.Invalidf("the oid %q is not one in numbers, such as %s", s, uptimeOID)
	}
	return strings.Join(parts, "."), nil
}

// The protocols by name, in capitals and with no hyphen.
var (
	snmpAuth = map[string]gosnmp.SnmpV3AuthProtocol{
		"MD5": gosnmp.MD5, "SHA": gosnmp.SHA, "SHA224": gosnmp.SHA224, "SHA256": gosnmp.SHA256,
		"SHA384": gosnmp.SHA384, "SHA512": gosnmp.SHA512,
	}
	// The two AES names that end in C make the key the way Cisco does.
	snmpPriv = map[string]gosnmp.SnmpV3PrivProtocol{
		"DES": gosnmp.DES, "AES": gosnmp.AES, "AES192": gosnmp.AES192, "AES256": gosnmp.AES256,
		"AES192C": gosnmp.AES192C, "AES256C": gosnmp.AES256C,
	}
)

// snmpClient returns a client with the version and the sign-in of params, and
// the OID to read. It sends each request once: a lost packet counts, as in ping.
func snmpClient(params map[string]string) (*gosnmp.GoSNMP, string, error) {
	oid, err := parseOID(cmp.Or(params["oid"], uptimeOID))
	if err != nil {
		return nil, "", err
	}
	// The deadline of the check ends a request, so this limit is never the first.
	c := &gosnmp.GoSNMP{Timeout: time.Hour}
	switch v := params["version"]; v {
	case "1":
		c.Version = gosnmp.Version1
	case "", "2c":
		c.Version = gosnmp.Version2c
	case "3":
		c.Version = gosnmp.Version3
		return c, oid, signInV3(c, params)
	default:
		return nil, "", domain.Invalidf("unknown SNMP version %q: use 1, 2c or 3", v)
	}
	if c.Community = params["community"]; c.Community == "" {
		return nil, "", domain.Invalidf("the parameter community is required for SNMP versions 1 and 2c")
	}
	return c, oid, nil
}

// signInV3 sets the user of SNMPv3. The passwords say how safe the check is:
// with none it is open, one signs it, and the second encrypts it too.
func signInV3(c *gosnmp.GoSNMP, params map[string]string) error {
	user := &gosnmp.UsmSecurityParameters{
		UserName:               params["username"],
		AuthenticationProtocol: gosnmp.NoAuth, AuthenticationPassphrase: params["auth_password"],
		PrivacyProtocol: gosnmp.NoPriv, PrivacyPassphrase: params["priv_password"],
	}
	if user.UserName == "" {
		return domain.Invalidf("the parameter username is required for SNMP version 3")
	}
	c.SecurityModel, c.SecurityParameters, c.ContextName = gosnmp.UserSecurityModel, user, params["context"]
	c.MsgFlags = gosnmp.NoAuthNoPriv
	if hasAuth, err := protocol(params, "auth", snmpAuth, &user.AuthenticationProtocol); err != nil {
		return err
	} else if hasAuth {
		c.MsgFlags = gosnmp.AuthNoPriv
	}
	if hasPriv, err := protocol(params, "priv", snmpPriv, &user.PrivacyProtocol); err != nil {
		return err
	} else if hasPriv && c.MsgFlags != gosnmp.AuthNoPriv {
		return domain.Invalidf("SNMP version 3 encrypts only with authentication: set auth_protocol and auth_password too")
	} else if hasPriv {
		c.MsgFlags = gosnmp.AuthPriv
	}
	return nil
}

// protocol reads NAME_protocol and NAME_password, which go together.
func protocol[P any](params map[string]string, name string, known map[string]P, dst *P) (bool, error) {
	proto, password := params[name+"_protocol"], params[name+"_password"]
	if proto == "" && password == "" {
		return false, nil
	}
	if proto == "" || password == "" {
		return false, domain.Invalidf("%s_protocol and %s_password go together: set both or none", name, name)
	}
	p, ok := known[strings.ReplaceAll(strings.ToUpper(proto), "-", "")]
	if !ok {
		return false, domain.Invalidf("unknown %s_protocol %q", name, proto)
	}
	if len(password) < 8 { // RFC 3414, section 11.2: agents take no shorter one
		return false, domain.Invalidf("%s_password needs 8 characters or more", name)
	}
	*dst = p
	return true, nil
}

// oneLine puts text on one line, as the message of a check shows it.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// expected returns the parameter expect in the form of snmpValue, so that a copy
// of a value that netwatch or another tool shows matches.
func expected(s string) string {
	if oid, err := parseOID(s); err == nil && strings.HasPrefix(strings.TrimSpace(s), ".") {
		return oid
	}
	return oneLine(s)
}

// snmpValue returns the value as text, and false when the agent has none.
func snmpValue(v gosnmp.SnmpPDU) (string, bool) {
	switch v.Type {
	case gosnmp.NoSuchObject, gosnmp.NoSuchInstance, gosnmp.EndOfMibView, gosnmp.Null:
		return "", false
	case gosnmp.TimeTicks: // hundredths of a second
		ticks := time.Duration(gosnmp.ToBigInt(v.Value).Int64())
		return (ticks * 10 * time.Millisecond).Truncate(time.Second).String(), true
	}
	switch value := v.Value.(type) {
	case nil: // of a type that the library cannot read
		return "", false
	case []byte:
		text := string(value)
		if utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
			return oneLine(text), true
		}
		return strings.ReplaceAll(fmt.Sprintf("% x", value), " ", ":"), true // such as a MAC address
	case string:
		return strings.TrimPrefix(value, "."), true // an OID, or an address
	default:
		return fmt.Sprint(value), true
	}
}
