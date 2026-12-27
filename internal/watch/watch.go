// Package watch says whether an app is up for someone outside: on this
// machine while testing (Probe), and in production as a CloudWatch Synthetics
// canary with an alarm that sends mail (Enable). Both run the same checks,
// index.js.
//
// What runs in the cloud costs money for as long as it runs, so its cost is
// part of the design: see cost.go.
package watch

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed index.js
var script []byte

// Check is one thing looked at in a run.
type Check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	MS   int    `json:"ms"`
	Got  string `json:"got"` // what is wrong, when it is not OK
}

// Result is one run of the checks.
type Result struct {
	OK     bool    `json:"ok"`
	Checks []Check `json:"checks"`
}

// Problems is what is wrong, in one line.
func (r Result) Problems() string {
	var out []string
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c.Name+": "+c.Got)
		}
	}
	return strings.Join(out, "; ")
}

// Slowest is the longest a check took.
func (r Result) Slowest() time.Duration {
	n := 0
	for _, c := range r.Checks {
		n = max(n, c.MS)
	}
	return time.Duration(n) * time.Millisecond
}

// Probe runs the checks once against origin from this machine. An app that is
// down is a Result, not an error.
func Probe(ctx context.Context, origin string, site bool) (Result, error) {
	var r Result
	node, err := exec.LookPath("node")
	if err != nil {
		return r, errors.New("nshc watch runs its checks under Node, the way the cloud does; install Node 22 or newer")
	}
	dir, err := os.MkdirTemp("", "nshc-watch-")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "index.js")
	if err := os.WriteFile(file, script, 0o600); err != nil {
		return r, err
	}
	c := exec.CommandContext(ctx, node, file, "run")
	c.Env = append(os.Environ(), "NSHC_WATCH_URL="+origin, "NSHC_WATCH_SITE="+siteFlag(site))
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return r, fmt.Errorf("the checks did not run (they need Node 22 or newer): %v %s", err, strings.TrimSpace(stderr.String()))
	}
	return r, json.Unmarshal(out, &r)
}

func siteFlag(site bool) string {
	if site {
		return "1"
	}
	return "0"
}

// Origin checks what a person or a project gave as the app's address.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an origin such as https://todo.example.com", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// Public says why a canary could not reach origin, or nil.
func Public(origin string) error {
	u, err := url.Parse(origin)
	if err != nil {
		return err
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(h)
	isCGNAT := false
	if ip4 := ip.To4(); ip4 != nil {
		isCGNAT = ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
	}
	switch {
	case u.Scheme != "https":
		return fmt.Errorf("%s is not https: what is watched from the cloud is the app's public address", origin)
	case h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || !strings.Contains(h, ".") && ip == nil,
		ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || isCGNAT):
		return fmt.Errorf("%s is an address of this machine or network, which the cloud cannot reach", origin)
	}
	return nil
}
