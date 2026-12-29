package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
)

var (
	// requestWait limits a request that the daemon answers at once.
	requestWait = 15 * time.Second
	// slowWait limits a check now and an import. A spread check takes a whole
	// interval, and an import writes each row to the disk.
	slowWait = domain.AllowedIntervals[len(domain.AllowedIntervals)-1] + requestWait
)

// noAnswer is the error of a request that the daemon did not answer.
type noAnswer struct{ error }

// send makes one request to the API and returns the body of the answer. path
// comes after /api/v1/. A body of bytes is an import document; any other goes as JSON.
func send(method, path string, body any) ([]byte, error) {
	return sendWithin(requestWait, method, path, body)
}

func sendWithin(limit time.Duration, method, path string, body any) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	raw, isRaw := body.([]byte)
	contentType := "application/yaml"
	if !isRaw && body != nil {
		contentType = "application/json"
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	base, client := daemonAddr()
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v1/"+path, bytes.NewReader(raw))
	if err != nil {
		return nil, noAnswer{err}
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if tok := os.Getenv("NETWATCH_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, noAnswer{err}
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, noAnswer{err}
	}
	if resp.StatusCode/100 != 2 {
		return nil, refusal(resp, answer)
	}
	return bytes.TrimSpace(answer), nil
}

// daemonAddr returns where the daemon is, without a last "/", and a client for it.
func daemonAddr() (string, *http.Client) {
	client := &http.Client{CheckRedirect: keepMethod}
	if sock := os.Getenv("NETWATCH_SOCK"); sock != "" {
		client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
		return "http://netwatch.sock", client
	}
	base := os.Getenv("NETWATCH_URL")
	if base == "" {
		base = "http://" + buildinfo.DefaultHTTPAddr
	}
	return strings.TrimRight(base, "/"), client
}

// keepMethod follows a redirect of a GET only. Go turns any other method into a
// GET, and a delete that only read the monitor would look like a success.
func keepMethod(_ *http.Request, via []*http.Request) error {
	if via[0].Method != http.MethodGet || len(via) >= 10 {
		return http.ErrUseLastResponse
	}
	return nil
}

// refusal is the error for an answer other than 2xx.
func refusal(resp *http.Response, answer []byte) error {
	if to := resp.Header.Get("Location"); to != "" {
		return fmt.Errorf("%s: the daemon is at another address, %s: set NETWATCH_URL", resp.Status, to)
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(answer, &body) != nil || body.Error == "" {
		body.Error = resp.Status // a proxy answered, not the daemon
	}
	if resp.StatusCode == http.StatusUnauthorized {
		body.Error += ": set NETWATCH_TOKEN, or set NETWATCH_SOCK and run as the daemon's user"
	}
	return errors.New(body.Error)
}

// get reads one answer into v.
func get(path string, v any) error {
	b, err := send(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	return decode(b, v)
}

func decode(answer []byte, v any) error {
	if err := json.Unmarshal(answer, v); err != nil {
		return fmt.Errorf("unexpected reply from the daemon: %w: %s", err, trunc(string(answer), 200))
	}
	return nil
}

// fail tells the user what went wrong and returns the exit code for it.
func fail(err error) int {
	if errors.As(err, new(noAnswer)) {
		fmt.Fprintf(stderr, "cannot reach the daemon: %v\n(set NETWATCH_URL or NETWATCH_SOCK)\n", err)
		return ExitUnavailable
	}
	fmt.Fprintln(stderr, err)
	return ExitFailed
}

// passOn makes a request and prints the answer as the daemon sent it.
func passOn(method, path string, body any) int {
	return printAnswer(send(method, path, body))
}

func printAnswer(b []byte, err error) int {
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, string(b))
	return ExitOK
}

// printJSON prints v with indents.
func printJSON(v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return ExitOK
}

// monitorPath is the path of a monitor, with its ID escaped, and what follows it.
func monitorPath(id, rest string) string { return "monitors/" + url.PathEscape(id) + rest }
