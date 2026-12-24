package migrate

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"nshc/internal/backend"
	"nshc/internal/conformance"
	"nshc/internal/project"
	"nshc/internal/provider"
)

type testCreds map[string]string

func (m testCreds) Lookup(_, key string) string { return m[key] }

// mailbox is a mail server that accepts every message and keeps the last
// body. It listens on every interface, so a container reaches it too.
type mailbox struct {
	port string
	mu   sync.Mutex
	last string
	got  chan struct{}
}

func newMailbox(t *testing.T) *mailbox {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	m := &mailbox{port: port, got: make(chan struct{}, 16)}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mailbox) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 test mailbox")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 test")
		case strings.HasPrefix(cmd, "DATA"):
			say("354 go on")
			var body strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				body.WriteString(l)
			}
			m.mu.Lock()
			m.last = body.String()
			m.mu.Unlock()
			m.got <- struct{}{}
			say("250 kept")
		case strings.HasPrefix(cmd, "QUIT"):
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

var codeInMail = regexp.MustCompile(`[0-9]{6}`)

// A docker target is a PostgreSQL database and the entry function in a
// container that nshc builds and runs. The app moves there from Cloudflare
// with its data, the entry is deployed during the migration, a member signs
// in with a code that the container sent by SMTP, and the entry passes the
// protocol's checks over HTTP, writes included.
func TestDockerTarget(t *testing.T) {
	if os.Getenv("NSHC_SKIP_PG") != "" {
		t.Skip("NSHC_SKIP_PG set")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker is not running")
	}
	ctx := context.Background()
	admin, err := backend.EnsurePG(ctx, os.Getenv("NSHC_PG_URL"), func(s string) { t.Log(s) })
	if err != nil {
		t.Skipf("no PostgreSQL: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mail := newMailbox(t)
	dir := filepath.Join(t.TempDir(), "boxed")
	must(project.Init(dir, "a@x.io", "todo.example.com"))
	env := func() *Env {
		e := newEnv(t, dir)
		e.Creds = testCreds{
			provider.KeyPGURL:    os.Getenv("NSHC_PG_URL"),
			provider.KeyMailFrom: "login@example.com",
			provider.KeySMTPURL:  "smtp://127.0.0.1:" + mail.port,
		}
		return e
	}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "--force", "nshc-boxed-docker-01").Run()
		exec.Command("docker", "rmi", "--force", "nshc-boxed-docker-01").Run()
		for _, tg := range newEnv(t, dir).S.Targets {
			if tg.Kind == "docker" {
				_ = backend.DropPGDatabase(context.Background(), admin, tg.Locator)
			}
		}
	})

	must(env().Deploy(ctx, "cf"))
	e := env()
	b, err := e.Open(ctx, e.S.ActiveTarget())
	must(err)
	id := backend.OTPIdentity("cf", "a@x.io")
	must(b.API().SignIn(ctx, id))
	_, err = b.API().Create(ctx, id, "todos", map[string]any{"title": "moved in a box"}, "req-box-1")
	must(err)
	b.Close()

	must(env().Migrate(ctx, Options{To: "docker"}))
	e = env()
	tg := e.S.ActiveTarget()
	if tg == nil || tg.Kind != "docker" || !strings.HasPrefix(tg.Entry, "http://127.0.0.1:") {
		t.Fatalf("after the migration the write end is %+v", tg)
	}

	results := conformance.Run(ctx, conformance.Options{
		Origin: tg.Entry, Email: "a@x.io", Write: true, Collection: &e.P.App.Collections[0],
		Code: func() (string, error) {
			<-mail.got
			mail.mu.Lock()
			defer mail.mu.Unlock()
			if strings.Contains(mail.last, "password") {
				return "", fmt.Errorf("the mail carries more than a code")
			}
			return codeInMail.FindString(mail.last[strings.Index(mail.last, "\r\n\r\n")+4:]), nil
		},
	})
	ran := 0
	for _, r := range results {
		if r.Skipped != "" {
			continue
		}
		ran++
		if !r.OK {
			t.Errorf("✗ %s: %s", r.Name, r.Got)
		}
	}
	if ran < 20 {
		t.Errorf("only %d checks ran against the container", ran)
	}

	// The record made on Cloudflare is there, behind the container.
	b, err = e.Open(ctx, tg)
	must(err)
	defer b.Close()
	recs, err := b.API().List(ctx, backend.OTPIdentity("aws", "a@x.io"), "todos")
	must(err)
	if len(recs) != 1 || recs[0].Fields["title"] != "moved in a box" {
		t.Errorf("records after the move: %+v", recs)
	}

	// Deployed without a sender, the entry cannot sign anyone in. The
	// transcript says so, and how to sign in on this machine meanwhile.
	var with, without bytes.Buffer
	e = env()
	e.Yes, e.Out = true, &with
	must(e.Deploy(ctx, "docker"))
	e = env()
	e.Yes, e.Out = true, &without
	e.Creds = testCreds{provider.KeyPGURL: os.Getenv("NSHC_PG_URL")}
	must(e.Deploy(ctx, "docker"))
	if strings.Contains(with.String(), "mail_not_configured") {
		t.Errorf("a deploy with a sender warns about mail:\n%s", with.String())
	}
	if out := without.String(); !strings.Contains(out, "mail_not_configured") || !strings.Contains(out, "nshc serve --target "+tg.Name+" --dev-code") {
		t.Errorf("a deploy without a sender does not say so:\n%s", out)
	}
}
