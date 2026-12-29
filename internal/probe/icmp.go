package probe

import (
	"context"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"

	"netwatch/internal/domain"
)

// ICMPProbe sends echo requests. Requires CAP_NET_RAW or net.ipv4.ping_group_range.
type ICMPProbe struct {
	seq atomic.Uint32
}

func NewICMPProbe() *ICMPProbe { return &ICMPProbe{} }

func (p *ICMPProbe) Type() domain.CheckType { return domain.CheckICMP }

func (p *ICMPProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{
		MonitorID: spec.MonitorID,
		StartedAt: time.Now().UTC(),
		Sent:      1,
	}
	host := spec.Target
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ipAddr, err := resolveIP(ctx, host, spec.IPFamily)
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}
	obs.ResolvedIP = ipAddr.String()
	if ipAddr.To4() == nil {
		// Only ICMPv4 echo is built. Say so instead of failing on the IPv4 socket.
		obs.Outcome = domain.OutcomeError
		obs.Message = "icmp: IPv6 targets are not supported"
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}

	c, network, err := openICMP()
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.CollectorSelf = true
		obs.Message = fmt.Sprintf("icmp open: %v (need CAP_NET_RAW or ping_group_range)", err)
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}
	defer c.Close()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Second)
	}
	_ = c.SetDeadline(deadline)
	defer context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })()

	echoID := os.Getpid() & 0xffff
	seq := int(p.seq.Add(1) & 0xffff)
	// On SOCK_DGRAM icmp (udp4), the kernel replaces Echo.ID with the local UDP port.
	if network == "udp4" {
		if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
			echoID = ua.Port
		}
	}
	msg := icmp.Message{
		Type: ipv4.ICMPTypeEcho,
		Code: 0,
		Body: &icmp.Echo{ID: echoID, Seq: seq, Data: []byte("netwatch")},
	}
	wb, err := msg.Marshal(nil)
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}

	if network == "udp4" {
		if _, err := c.WriteTo(wb, &net.UDPAddr{IP: ipAddr}); err != nil {
			return finishICMPErr(obs, startMono, err, ctx)
		}
	} else {
		if _, err := c.WriteTo(wb, &net.IPAddr{IP: ipAddr}); err != nil {
			return finishICMPErr(obs, startMono, err, ctx)
		}
	}

	rb := make([]byte, 1500)
	for {
		n, peer, err := c.ReadFrom(rb)
		if err != nil {
			return finishICMPErr(obs, startMono, err, ctx)
		}
		if !peerIPMatches(peer, ipAddr) {
			continue
		}
		// Some stacks deliver an IPv4 header; others (and udp4) deliver ICMP only.
		payload := rb[:n]
		if network != "udp4" && n >= 20 && rb[0]>>4 == 4 {
			hdrLen := int(rb[0]&0x0f) * 4
			if hdrLen >= 20 && n >= hdrLen {
				payload = rb[hdrLen:n]
			}
		}
		rm, err := icmp.ParseMessage(1, payload) // 1 = IPv4 ICMP
		if err != nil {
			continue
		}
		if rm.Type != ipv4.ICMPTypeEchoReply {
			continue
		}
		echo, ok := rm.Body.(*icmp.Echo)
		if !ok || echo.ID != echoID || echo.Seq != seq {
			continue
		}
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		obs.OK = 1
		obs.RTTsNs = []int64{obs.ElapsedNs}
		obs.Outcome = domain.OutcomeOK
		return obs, nil
	}
}

func finishICMPErr(obs domain.Observation, startMono time.Time, err error, ctx context.Context) (domain.Observation, error) {
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if ctx.Err() != nil || isTimeout(err) {
		obs.Outcome = domain.OutcomeTimeout
		obs.Timeouts = 1
	} else {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
	}
	return obs, nil
}

func peerIPMatches(peer net.Addr, want net.IP) bool {
	var got net.IP
	switch a := peer.(type) {
	case *net.IPAddr:
		got = a.IP
	case *net.UDPAddr:
		got = a.IP
	default:
		host, _, err := net.SplitHostPort(peer.String())
		if err != nil {
			got = net.ParseIP(peer.String())
		} else {
			got = net.ParseIP(host)
		}
	}
	if got == nil || want == nil {
		return false
	}
	// udp4 peers are often IPv4-mapped (::ffff:x.x.x.x); compare as IPv4 when possible.
	if v4 := got.To4(); v4 != nil {
		got = v4
	}
	if v4 := want.To4(); v4 != nil {
		want = v4
	}
	return got.Equal(want)
}

func openICMP() (*icmp.PacketConn, string, error) {
	if c, err := icmp.ListenPacket("udp4", "0.0.0.0"); err == nil {
		return c, "udp4", nil
	}
	c, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return nil, "", err
	}
	return c, "ip4:icmp", nil
}

func resolveIP(ctx context.Context, host string, fam domain.IPFamily) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var v4, v6 net.IP
	for _, a := range ips {
		if a.IP.To4() != nil && v4 == nil {
			v4 = a.IP
		}
		if a.IP.To4() == nil && a.IP.To16() != nil && v6 == nil {
			v6 = a.IP
		}
	}
	switch fam {
	case domain.IPv4:
		if v4 == nil {
			return nil, fmt.Errorf("no A record for %s", host)
		}
		return v4, nil
	case domain.IPv6:
		if v6 == nil {
			return nil, fmt.Errorf("no AAAA record for %s", host)
		}
		return v6, nil
	default:
		if v4 != nil {
			return v4, nil
		}
		if v6 != nil {
			return v6, nil
		}
		return nil, fmt.Errorf("no addresses for %s", host)
	}
}
