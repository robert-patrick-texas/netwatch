package probe

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// DNSProbe resolves a name and optionally checks for an expected answer.
type DNSProbe struct {
	Resolver *net.Resolver
}

func NewDNSProbe() *DNSProbe {
	return &DNSProbe{Resolver: net.DefaultResolver}
}

func (p *DNSProbe) Type() domain.CheckType { return domain.CheckDNS }

func (p *DNSProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{MonitorID: spec.MonitorID, StartedAt: time.Now().UTC(), Sent: 1}
	name := spec.Target
	qtype := strings.ToUpper(spec.Params["qtype"])
	if qtype == "" {
		qtype = "A"
	}
	resolver := p.Resolver
	if server := spec.Params["server"]; server != "" {
		addr := netutil.JoinHostPort(server, "53")
		resolver = &net.Resolver{
			PreferGo: true,
			// Keep the network the resolver asks for: it retries a truncated
			// UDP answer over TCP.
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{}
				return d.DialContext(ctx, network, addr)
			},
		}
	}

	var err error
	var addrs []string
	switch qtype {
	case "A", "AAAA", "ANY":
		ips, e := resolver.LookupIPAddr(ctx, name)
		err = e
		for _, ip := range ips {
			if qtype == "A" && ip.IP.To4() == nil {
				continue
			}
			if qtype == "AAAA" && ip.IP.To4() != nil {
				continue
			}
			addrs = append(addrs, ip.IP.String())
		}
	case "CNAME":
		cname, e := resolver.LookupCNAME(ctx, name)
		err = e
		if cname != "" {
			addrs = []string{cname}
		}
	case "TXT":
		txts, e := resolver.LookupTXT(ctx, name)
		err = e
		addrs = txts
	default:
		// Other types (MX, NS, ...) would need their own lookups. Do not
		// answer them with A records: that would pass a check it never made.
		obs.Outcome = domain.OutcomeError
		obs.Message = fmt.Sprintf("unsupported qtype %q (use A, AAAA, ANY, CNAME or TXT)", qtype)
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}

	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome, obs.Message = domain.OutcomeFail, err.Error()
		}
		return obs, nil
	}
	if len(addrs) == 0 {
		obs.Outcome = domain.OutcomeFail
		obs.Message = "no answers"
		return obs, nil
	}
	obs.ResolvedIP = addrs[0]
	obs.Message = fmt.Sprintf("%s=%s", qtype, strings.Join(addrs, ","))
	if expect := spec.Params["expect"]; expect != "" {
		found := false
		exactIP := net.ParseIP(expect) != nil
		for _, a := range addrs {
			if exactIP {
				if a == expect {
					found = true
					break
				}
				continue
			}
			if strings.EqualFold(a, expect) {
				found = true
				break
			}
		}
		if !found {
			obs.Outcome = domain.OutcomeFail
			obs.Message = fmt.Sprintf("expected %q in %v", expect, addrs)
			return obs, nil
		}
	}
	obs.OK = 1
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}
