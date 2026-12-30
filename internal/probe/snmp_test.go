package probe

import (
	"context"
	"encoding/hex"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"netwatch/internal/domain"
)

// snmpAgent answers what reply makes of a request: for versions 1 and 2c with the
// community "s3cret", and for version 3 with the user "open". It is silent for any
// other, as real agents are. It returns its address. scripts/test-snmp.sh tests
// against Net-SNMP, with the passwords of version 3.
func snmpAgent(t *testing.T, listen string, version gosnmp.SnmpVersion, reply func(*gosnmp.SnmpPacket) []byte) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", listen)
	if err != nil {
		t.Skip("cannot listen on ", listen, ": ", err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 2000)
		for {
			n, peer, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			req, err := (&gosnmp.GoSNMP{
				Version: version, SecurityModel: gosnmp.UserSecurityModel,
				SecurityParameters: &gosnmp.UsmSecurityParameters{UserName: "open"},
			}).SnmpDecodePacket(buf[:n])
			if err != nil || req.Version != version || req.PDUType != gosnmp.GetRequest || version != gosnmp.Version3 && req.Community != "s3cret" {
				continue
			}
			_, _ = conn.WriteTo(reply(req), peer)
		}
	}()
	return conn.LocalAddr().String()
}

// answer sends a packet that change made of the request.
func answer(change func(*gosnmp.SnmpPacket)) func(*gosnmp.SnmpPacket) []byte {
	return func(p *gosnmp.SnmpPacket) []byte {
		p.PDUType = gosnmp.GetResponse
		change(p)
		out, _ := p.MarshalMsg()
		return out
	}
}

// value makes an answer that holds one value.
func value(typ gosnmp.Asn1BER, v any) func(*gosnmp.SnmpPacket) []byte {
	return answer(func(p *gosnmp.SnmpPacket) { p.Variables[0].Type, p.Variables[0].Value = typ, v })
}

// report makes the error report of SNMPv3 that counter names.
func report(counter string) func(*gosnmp.SnmpPacket) []byte {
	return answer(func(p *gosnmp.SnmpPacket) {
		p.PDUType = gosnmp.Report
		p.Variables = []gosnmp.SnmpPDU{{Name: counter, Type: gosnmp.Counter32, Value: uint32(13)}}
		user := p.SecurityParameters.(*gosnmp.UsmSecurityParameters)
		user.AuthoritativeEngineID, user.AuthoritativeEngineBoots, user.AuthoritativeEngineTime = "engine-1", 1, 1
	})
}

func TestSNMPProbe(t *testing.T) {
	const port5 = "1.3.6.1.2.1.2.2.1.8.5" // ifOperStatus.5
	for _, tc := range []struct {
		name    string
		listen  string
		version gosnmp.SnmpVersion
		reply   func(*gosnmp.SnmpPacket) []byte
		params  map[string]string
		outcome domain.Outcome
		message string
	}{
		{"uptime over 2c", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.TimeTicks, uint32(100*(3*3600+62))), nil,
			domain.OutcomeOK, "1.3.6.1.2.1.1.3.0 = 3h1m2s"},
		{"version 1", "127.0.0.1:0", gosnmp.Version1, value(gosnmp.TimeTicks, uint32(100)), map[string]string{"version": "1"},
			domain.OutcomeOK, "1.3.6.1.2.1.1.3.0 = 1s"},
		{"over IPv6", "[::1]:0", gosnmp.Version2c, value(gosnmp.TimeTicks, uint32(100)), nil,
			domain.OutcomeOK, "1.3.6.1.2.1.1.3.0 = 1s"},
		{"expected", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.Integer, 1), map[string]string{"oid": "." + port5, "expect": "1"},
			domain.OutcomeOK, port5 + " = 1"},
		{"an OID with zeros in front", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.Integer, 1), map[string]string{"oid": "01.3.06.1.2.1.2.2.1.8.5"},
			domain.OutcomeOK, port5 + " = 1"},
		{"expected text of two lines", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.OctetString, "Router OS\r\nVersion 1 "), map[string]string{"expect": "Router OS  Version 1 "},
			domain.OutcomeOK, "1.3.6.1.2.1.1.3.0 = Router OS Version 1"},
		{"expected OID with a dot in front", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.ObjectIdentifier, ".1.3.6.1.4.1.9"), map[string]string{"expect": ".1.3.6.1.4.1.9"},
			domain.OutcomeOK, "1.3.6.1.2.1.1.3.0 = 1.3.6.1.4.1.9"},
		{"not expected", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.Integer, 2), map[string]string{"oid": port5, "expect": "1"},
			domain.OutcomeFail, port5 + " = 2, expected 1"},
		{"no such value", "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.NoSuchInstance, nil), map[string]string{"oid": port5},
			domain.OutcomeFail, "the agent has no value for " + port5},
		{"error of version 1", "127.0.0.1:0", gosnmp.Version1, answer(func(p *gosnmp.SnmpPacket) { p.Error, p.ErrorIndex = gosnmp.NoSuchName, 1 }),
			map[string]string{"version": "1", "oid": port5}, domain.OutcomeFail, "the agent answers NoSuchName for " + port5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]string{"community": "s3cret"}
			for k, v := range tc.params {
				params[k] = v
			}
			addr := snmpAgent(t, tc.listen, tc.version, tc.reply)
			obs, err := NewSNMPProbe().Check(ctxTimeout(t, 5*time.Second), domain.MonitorSpec{MonitorID: "m", Target: addr, Params: params})
			if err != nil {
				t.Fatal(err)
			}
			if obs.Outcome != tc.outcome || obs.Message != tc.message {
				t.Fatalf("%s %q, want %s %q", obs.Outcome, obs.Message, tc.outcome, tc.message)
			}
			if host, _, _ := net.SplitHostPort(addr); obs.ResolvedIP != host || obs.MonitorID != "m" {
				t.Fatalf("address %q of monitor %q", obs.ResolvedIP, obs.MonitorID)
			}
			if tc.outcome != domain.OutcomeOK {
				wantNoRTT(t, obs)
			} else if obs.OK != 1 || len(obs.RTTsNs) != 1 || obs.RTTsNs[0] <= 0 || obs.RTTsNs[0] >= obs.ElapsedNs {
				t.Fatalf("latency: %+v", obs)
			}
		})
	}
}

// TestSNMPBadAnswers has agents that answer, but not with the value. None may pass,
// and no message may show the community: some errors of the library print the
// packet in hex, and that holds it.
func TestSNMPBadAnswers(t *testing.T) {
	uptime := value(gosnmp.TimeTicks, uint32(100))
	for name, tc := range map[string]struct {
		version gosnmp.SnmpVersion
		reply   func(*gosnmp.SnmpPacket) []byte
		message string
	}{
		"clock never right":  {gosnmp.Version3, report(".1.3.6.1.6.3.15.1.1.2.0"), "report"},
		"engine never known": {gosnmp.Version3, report(".1.3.6.1.6.3.15.1.1.4.0"), "report"},
		"another OID": {gosnmp.Version2c, answer(func(p *gosnmp.SnmpPacket) {
			p.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.2.1.1.5.0", Type: gosnmp.OctetString, Value: "core-1"}}
		}), "another OID"},
		"a value of no known type": {gosnmp.Version2c, func(p *gosnmp.SnmpPacket) []byte {
			out := uptime(p)
			out[len(out)-3] = 0x45 // the type of the value: 43 01 64
			return out
		}, "no value"},
		"a version of no bytes": {gosnmp.Version2c, func(p *gosnmp.SnmpPacket) []byte {
			out := uptime(p) // 30 length, 02 01 01, ...
			return append([]byte{0x30, out[1] - 1, 0x02, 0x00}, out[5:]...)
		}, "cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := domain.MonitorSpec{Target: snmpAgent(t, "127.0.0.1:0", tc.version, tc.reply), Params: map[string]string{"community": "s3cret"}}
			if tc.version == gosnmp.Version3 {
				spec.Params = map[string]string{"version": "3", "username": "open"}
			}
			obs, _ := NewSNMPProbe().Check(ctxTimeout(t, 5*time.Second), spec)
			if obs.Outcome != domain.OutcomeFail || !strings.Contains(obs.Message, tc.message) {
				t.Errorf("%s %q, want fail with %q", obs.Outcome, obs.Message, tc.message)
			}
			if strings.Contains(obs.Message, "s3cret") || strings.Contains(obs.Message, hex.EncodeToString([]byte("s3cret"))) {
				t.Errorf("the message holds the community: %q", obs.Message)
			}
			wantNoRTT(t, obs)
		})
	}
}

// TestSNMPCancelBetweenRequests ends the check while the library goes from one
// request of SNMPv3 to the next. The race detector must stay quiet.
func TestSNMPCancelBetweenRequests(t *testing.T) {
	for i := range 400 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		addr := snmpAgent(t, "127.0.0.1:0", gosnmp.Version3, func(p *gosnmp.SnmpPacket) []byte {
			out := report(".1.3.6.1.6.3.15.1.1.4.0")(p)
			time.AfterFunc(time.Duration(i)*time.Microsecond, cancel) // some hit the gap between two requests
			return out
		})
		obs, _ := NewSNMPProbe().Check(ctx, domain.MonitorSpec{Target: addr, Params: map[string]string{"version": "3", "username": "open"}})
		if obs.Outcome == domain.OutcomeOK {
			t.Fatalf("a canceled check passes: %+v", obs)
		}
	}
}

// TestSNMPNoAnswer checks that a wrong community is a timeout with a hint, that
// a closed port fails at once, and that neither names the community.
func TestSNMPNoAnswer(t *testing.T) {
	addr := snmpAgent(t, "127.0.0.1:0", gosnmp.Version2c, value(gosnmp.TimeTicks, uint32(1)))
	spec := domain.MonitorSpec{Target: addr, Params: map[string]string{"community": "wrong-one"}}
	obs, _ := NewSNMPProbe().Check(ctxTimeout(t, 50*time.Millisecond), spec)
	if obs.Outcome != domain.OutcomeTimeout || obs.Timeouts != 1 || !strings.Contains(obs.Message, "community") {
		t.Fatalf("wrong community: %+v", obs)
	}
	wantNoRTT(t, obs)

	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec.Target = conn.LocalAddr().String()
	conn.Close()
	closed, _ := NewSNMPProbe().Check(ctxTimeout(t, 5*time.Second), spec)
	if closed.Outcome != domain.OutcomeFail || !strings.Contains(closed.Message, "refused") {
		t.Fatalf("closed port: %+v", closed)
	}
	for _, m := range []string{obs.Message, closed.Message} {
		if strings.Contains(m, "wrong-one") {
			t.Fatalf("the message holds the community: %q", m)
		}
	}
}

// TestSNMPCancelEndsTheCheck: a stop of the daemon must not wait for the timeout.
func TestSNMPCancelEndsTheCheck(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended := make(chan domain.Observation, 1)
	go func() {
		obs, _ := NewSNMPProbe().Check(ctx, domain.MonitorSpec{Target: conn.LocalAddr().String(), Params: map[string]string{"community": "s3cret"}})
		ended <- obs
	}()
	if _, _, err := conn.ReadFrom(make([]byte, 2000)); err != nil { // the request is out
		t.Fatal(err)
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the check did not end with its context")
	}
}

func TestCheckSNMP(t *testing.T) {
	v3 := func(kv ...string) map[string]string {
		m := map[string]string{"version": "3", "username": "u"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	auth := []string{"auth_protocol", "SHA-256", "auth_password", "12345678"}
	for _, tc := range []struct {
		name, target string
		params       map[string]string
		err          string // part of the message; "" means that the check is good
	}{
		{"2c", "192.0.2.1", map[string]string{"community": "c"}, ""},
		{"IPv6 with a port", "[2001:db8::1]:1161", map[string]string{"community": "c"}, ""},
		{"no community", "192.0.2.1", nil, "community is required"},
		{"unknown version", "192.0.2.1", map[string]string{"version": "2"}, `version "2"`},
		{"the smallest and the largest numbers", "192.0.2.1", map[string]string{"community": "c", "oid": ".01.3.4294967295"}, ""},
		{"an OID with a first number of 9", "192.0.2.1", map[string]string{"community": "c", "oid": "9.9.9"}, "9.9.9"},
		{"an OID with a number too large", "192.0.2.1", map[string]string{"community": "c", "oid": "1.3.4294967296"}, "4294967296"},
		{"an OID with 1.40", "192.0.2.1", map[string]string{"community": "c", "oid": "1.40.1"}, "1.40.1"},
		{"an OID by name", "192.0.2.1", map[string]string{"community": "c", "oid": "sysUpTime.0"}, "sysUpTime.0"},
		{"a port by name", "192.0.2.1:snmp", map[string]string{"community": "c"}, "192.0.2.1:snmp"},
		{"no host", ":161", map[string]string{"community": "c"}, ":161"},
		{"v3 with no user", "192.0.2.1", map[string]string{"version": "3"}, "username is required"},
		{"v3 open", "192.0.2.1", v3(), ""},
		{"v3 signed", "192.0.2.1", v3(auth...), ""},
		{"v3 encrypted", "192.0.2.1", v3(append(auth, "priv_protocol", "aes-256-c", "priv_password", "12345678")...), ""},
		{"password alone", "192.0.2.1", v3("auth_password", "12345678"), "go together"},
		{"protocol alone", "192.0.2.1", v3("auth_protocol", "SHA"), "go together"},
		{"encryption alone", "192.0.2.1", v3("priv_protocol", "AES", "priv_password", "12345678"), "only with authentication"},
		{"unknown protocol", "192.0.2.1", v3("auth_protocol", "SHA3", "auth_password", "12345678"), `"SHA3"`},
		{"short password", "192.0.2.1", v3("auth_protocol", "SHA", "auth_password", "1234567"), "8 characters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckSNMP(tc.target, tc.params)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), "1234567") {
				t.Fatalf("the error holds the password: %v", err)
			}
		})
	}
}

func TestSNMPValue(t *testing.T) {
	for _, tc := range []struct {
		typ  gosnmp.Asn1BER
		in   any
		want string
	}{
		{gosnmp.OctetString, []byte("core-1\n"), "core-1"},
		{gosnmp.OctetString, []byte{0x00, 0x1b, 0x54, 0xc2, 0x0a, 0x01}, "00:1b:54:c2:0a:01"},
		{gosnmp.OctetString, []byte{}, ""},
		{gosnmp.ObjectIdentifier, ".1.3.6.1.4.1.9.1.1", "1.3.6.1.4.1.9.1.1"},
		{gosnmp.IPAddress, "192.0.2.7", "192.0.2.7"},
		{gosnmp.Counter64, uint64(1) << 63, "9223372036854775808"},
	} {
		if got, ok := snmpValue(gosnmp.SnmpPDU{Type: tc.typ, Value: tc.in}); got != tc.want || !ok {
			t.Errorf("%v: %q %v, want %q", tc.in, got, ok, tc.want)
		}
	}
}
