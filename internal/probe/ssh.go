package probe

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// maxBanner is how much of the first line is read. RFC 4253 allows 255 bytes.
// A target can send a line that never ends.
const maxBanner = 1024

// SSHProbe checks TCP reachability and optional SSH banner (no auth by default).
type SSHProbe struct{}

func NewSSHProbe() *SSHProbe { return &SSHProbe{} }

func (p *SSHProbe) Type() domain.CheckType { return domain.CheckSSH }

func (p *SSHProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{MonitorID: spec.MonitorID, StartedAt: time.Now().UTC(), Sent: 1}
	addr := netutil.JoinHostPort(spec.Target, "22")
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome, obs.Message = domain.OutcomeFail, err.Error()
		}
		return obs, nil
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })()
	line, err := bufio.NewReader(io.LimitReader(conn, maxBanner)).ReadString('\n')
	if err == io.EOF && len(line) == maxBanner {
		err = fmt.Errorf("no line end in the first %d bytes", maxBanner)
	}
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome = domain.OutcomeFail
		}
		obs.Message = "banner read: " + err.Error()
		return obs, nil
	}
	banner := strings.TrimSpace(line)
	obs.Message = banner
	if !strings.HasPrefix(banner, "SSH-") {
		obs.Outcome = domain.OutcomeFail
		obs.Message = "unexpected banner: " + banner
		return obs, nil
	}
	if expect := spec.Params["expect_banner"]; expect != "" && !strings.Contains(banner, expect) {
		obs.Outcome = domain.OutcomeFail
		obs.Message = fmt.Sprintf("banner %q missing %q", banner, expect)
		return obs, nil
	}
	obs.OK = 1
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}
