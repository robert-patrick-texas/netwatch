package probe

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// pingNet holds what differs between a ping over IPv4 and one over IPv6.
type pingNet struct {
	unprivileged, raw, listen string
	proto                     int // the IP protocol number of its ICMP
	request, reply            icmp.Type
}

var (
	ping4 = pingNet{"udp4", "ip4:icmp", "0.0.0.0", 1, ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply}
	ping6 = pingNet{"udp6", "ip6:ipv6-icmp", "::", 58, ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply}
)

// ICMPProbe sends echo requests. Requires CAP_NET_RAW or net.ipv4.ping_group_range,
// which is for IPv6 too.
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
	ip, err := resolveIP(ctx, netutil.HostOf(spec.Target), spec.IPFamily)
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}
	obs.ResolvedIP = ip.String()

	pn := ping6
	if ip.IP.To4() != nil {
		pn = ping4
	}
	c, unprivileged, err := pn.open()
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
	var dst net.Addr = ip
	if unprivileged {
		dst = &net.UDPAddr{IP: ip.IP, Zone: ip.Zone}
		// The kernel replaces Echo.ID with the local port of this socket.
		if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
			echoID = ua.Port
		}
	}
	msg := icmp.Message{Type: pn.request, Body: &icmp.Echo{ID: echoID, Seq: seq, Data: []byte("netwatch")}}
	wb, err := msg.Marshal(nil) // the kernel fills in the checksum of ICMPv6
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}

	sent := time.Now() // the latency leaves out the lookup of the name
	if _, err := c.WriteTo(wb, dst); err != nil {
		return finishICMPErr(obs, startMono, err, ctx)
	}
	rb := make([]byte, 1500)
	for {
		n, peer, err := c.ReadFrom(rb)
		if err != nil {
			return finishICMPErr(obs, startMono, err, ctx)
		}
		if !peerIPMatches(peer, ip.IP) {
			continue
		}
		// Some stacks deliver an IPv4 header; others (and the unprivileged socket) deliver ICMP only.
		payload := rb[:n]
		if pn == ping4 && !unprivileged && n >= 20 && rb[0]>>4 == 4 {
			hdrLen := int(rb[0]&0x0f) * 4
			if hdrLen >= 20 && n >= hdrLen {
				payload = rb[hdrLen:n]
			}
		}
		rm, err := icmp.ParseMessage(pn.proto, payload)
		if err != nil {
			continue
		}
		if rm.Type != pn.reply {
			continue
		}
		echo, ok := rm.Body.(*icmp.Echo)
		if !ok || echo.ID != echoID || echo.Seq != seq {
			continue
		}
		obs.RTTsNs = []int64{time.Since(sent).Nanoseconds()}
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		obs.OK = 1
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

// open returns the unprivileged ping socket, else a raw one.
func (pn pingNet) open() (c *icmp.PacketConn, unprivileged bool, err error) {
	if c, err := icmp.ListenPacket(pn.unprivileged, pn.listen); err == nil {
		return c, true, nil
	}
	c, err = icmp.ListenPacket(pn.raw, pn.listen)
	return c, false, err
}

// resolveIP returns the address of host. A literal address stays as it is, with
// the zone of a link-local one, such as fe80::1%eth0.
func resolveIP(ctx context.Context, host string, fam domain.IPFamily) (*net.IPAddr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return &net.IPAddr{IP: a.AsSlice(), Zone: a.Zone()}, nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var v4, v6 *net.IPAddr
	for _, a := range ips {
		if a.IP.To4() != nil && v4 == nil {
			v4 = &a
		}
		if a.IP.To4() == nil && a.IP.To16() != nil && v6 == nil {
			v6 = &a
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
