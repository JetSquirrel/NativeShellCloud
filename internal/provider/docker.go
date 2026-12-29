package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/model"
	"nshc/internal/project"
)

func init() { Register(docker{}) }

// docker is the target for any machine that runs containers: a PostgreSQL
// database with row-level security, and the same Go entry function as on
// AWS, as a container that nshc builds and runs through the docker command
// line (DOCKER_HOST chooses the machine). The database is on the server of
// NSHC_PG_URL, or on the local nshc-pg container without one.
//
// nshc stops at an HTTP port. The hostname, TLS and whatever proxy stands in
// front are the operator's (SwitchRoute answers ErrNotBuiltIn).
type docker struct{}

func (docker) Kind() string       { return "docker" }
func (docker) NamePrefix() string { return "docker" }

// IdentityKind is the one of every PostgreSQL target: the schema is the same.
func (docker) IdentityKind() string { return "aws" }

// Caps are those of a PostgreSQL target on AWS: the database and the entry
// are the same. What stands around them differs.
func (docker) Caps() model.CapSet {
	set := aws{}.Caps()
	set.Native = map[string]string{"auth": "your SMTP server", "collection": "your PostgreSQL", "storage": "a directory of the Docker machine", "site": "container image", "api": "container"}
	return set
}

func (docker) Real(c Credentials) bool { return c.Lookup("", KeyPGURL) != "" }

func (p docker) Label(c Credentials) string {
	if p.Real(c) {
		return "PostgreSQL (NSHC_PG_URL) + container (Docker)"
	}
	return "PostgreSQL (local postgres:16) + container (Docker on this machine)"
}

func (docker) RealNote(Credentials) string {
	return "PostgreSQL from NSHC_PG_URL and a container on the Docker that the docker command reaches — nshc builds and runs the container; the hostname and TLS in front of it are yours"
}

func (docker) Allocate(_ context.Context, s *Project, name string) (string, error) {
	return "nshc_" + s.Slug + "_" + strings.ReplaceAll(name, "-", "_"), nil
}

func (docker) adminURL(ctx context.Context, s *Project, target string) (string, error) {
	return backend.EnsurePG(ctx, s.Creds.Lookup(target, KeyPGURL), s.Log)
}

func (p docker) Open(ctx context.Context, s *Project, t *project.Target) (backend.Backend, error) {
	url, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		return nil, err
	}
	return backend.OpenPGLocal(ctx, s.App, url, t.Locator)
}

func (docker) PlanBlockers(int) []string { return nil }

// containerName is the container of one target, and its image.
func containerName(s *Project, t *project.Target) string { return awsName("nshc", s.Slug, t.Name) }

const (
	dockerNet  = "nshc"                 // network shared with the local nshc-pg container
	dockerHost = "host.docker.internal" // this machine, seen from a container
	entryPort  = "8787"                 // where the entry listens inside its container
)

func dockerRun(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 1500 {
			msg = "…" + msg[len(msg)-1500:]
		}
		return "", fmt.Errorf("docker %s: %s", args[0], msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// fromContainer rewrites a URL that names this machine so that it still
// does from inside a container.
func fromContainer(u *url.URL) {
	if h := u.Hostname(); h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback()) {
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort(dockerHost, port)
		} else {
			u.Host = dockerHost
		}
	}
}

// DeployEntry builds the target's image (the entry function, the app's site,
// the database's CA bundle) and replaces the target's container with one
// from it. The container keeps its published port across deploys.
func (p docker) DeployEntry(ctx context.Context, s *Project, t *project.Target) (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", errors.New("a docker target needs the docker command line")
	}
	arch, err := dockerRun(ctx, "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return "", err
	}
	if arch == "aarch64" {
		arch = "arm64"
	} else if arch == "x86_64" {
		arch = "amd64"
	}
	bin, err := entryBinary(arch)
	if err != nil {
		return "", err
	}
	admin, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		return "", err
	}
	pw, err := entryPassword(s, t.Name)
	if err != nil {
		return "", err
	}
	b, err := backend.OpenPGLocal(ctx, s.App, admin, t.Locator)
	if err != nil {
		return "", err
	}
	role, err := b.SetEntryRole(ctx, pw)
	b.Close()
	if err != nil {
		return "", fmt.Errorf("entry role: %w", err)
	}
	dsn, err := url.Parse(admin)
	if err != nil {
		return "", err
	}
	dsn.User, dsn.Path = url.UserPassword(role, pw), "/"+t.Locator
	name := containerName(s, t)
	run := []string{"run", "-d", "--name", name, "--restart", "unless-stopped", "--add-host", dockerHost + ":host-gateway"}
	if s.Creds.Lookup(t.Name, KeyPGURL) == "" {
		// The stand-in database is a container too: the two meet on a
		// network of their own, where it answers by name.
		if _, err := dockerRun(ctx, "network", "inspect", dockerNet); err != nil {
			if _, err := dockerRun(ctx, "network", "create", dockerNet); err != nil {
				return "", err
			}
		}
		if _, err := dockerRun(ctx, "network", "connect", dockerNet, "nshc-pg"); err != nil && !strings.Contains(err.Error(), "already exists") {
			return "", err
		}
		dsn.Host = "nshc-pg:5432"
		run = append(run, "--network", dockerNet)
	} else {
		fromContainer(dsn)
	}

	work, err := os.MkdirTemp("", "nshc-image-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	file := "FROM gcr.io/distroless/static-debian12:nonroot\nCOPY --chmod=0755 entry /app/entry\n"
	if err := os.WriteFile(filepath.Join(work, "entry"), bin, 0o755); err != nil {
		return "", err
	}
	if dir, ok := strings.CutPrefix(t.Files, filesDir+":"); ok {
		// The files stay on this machine, where a migration reads them, and
		// outlive the container. It runs as whoever runs nshc (when non-root), so both can.
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(s.Dir, dir)
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		if strings.Contains(abs, ",") {
			return "", fmt.Errorf("files directory path %q must not contain commas for docker --mount", abs)
		}
		run = append(run, "--mount", "type=bind,source="+abs+",target=/files")
		if uid := os.Getuid(); uid > 0 {
			run = append(run, "--user", fmt.Sprintf("%d:%d", uid, os.Getgid()))
		}
	}
	vars := map[string]string{"NSHC_APP_NAME": s.Slug, "NSHC_ADDR": "0.0.0.0:" + entryPort}
	if q := dsn.Query(); q.Get("sslrootcert") != "" {
		ca, err := os.ReadFile(q.Get("sslrootcert"))
		if err != nil {
			return "", fmt.Errorf("the CA bundle of the database URL: %w", err)
		}
		if err := os.WriteFile(filepath.Join(work, "ca.pem"), ca, 0o644); err != nil {
			return "", err
		}
		file += "COPY --chmod=0644 ca.pem /app/ca.pem\n"
		q.Set("sslrootcert", "/app/ca.pem")
		dsn.RawQuery = q.Encode()
	}
	if s.SiteDir != "" {
		// Without dot files, so every cloud serves the same set (project.SiteDigest).
		if err := os.CopyFS(filepath.Join(work, "site"), noDotFS{os.DirFS(s.SiteDir)}); err != nil {
			return "", fmt.Errorf("copy site: %w", err)
		}
		file += "COPY site /app/site\n"
		vars["NSHC_SITE_DIR"] = "/app/site"
	}
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte(file+"ENTRYPOINT [\"/app/entry\"]\n"), 0o644); err != nil {
		return "", err
	}
	if _, err := dockerRun(ctx, "build", "--quiet", "--platform", "linux/"+arch, "--tag", name, work); err != nil {
		return "", err
	}

	if t.Files != "" {
		vars["NSHC_FILES"] = filesDir + ":/files"
	}
	model, _ := json.Marshal(s.App)
	vars["NSHC_MODEL"], vars["NSHC_DATABASE_URL"] = string(model), dsn.String()
	if h := s.Creds.Lookup(t.Name, KeyClientIP); h != "" {
		vars["NSHC_CLIENT_IP_HEADER"] = h
	}
	if from := s.Creds.Lookup(t.Name, KeyMailFrom); from != "" {
		mail, err := url.Parse(s.Creds.Lookup(t.Name, KeySMTPURL))
		if err != nil || mail.Host == "" {
			return "", errors.New("NSHC_MAIL_FROM is set: a docker target sends through NSHC_SMTP_URL (smtp://user:password@host:587), which is missing or not a URL")
		}
		fromContainer(mail)
		vars["NSHC_MAIL_FROM"], vars["NSHC_SMTP_URL"] = from, mail.String()
	}
	// The environment holds the database password: it reaches docker as a
	// private file, one NAME=value a line, taken as written.
	var env strings.Builder
	for k, v := range vars {
		if strings.ContainsAny(v, "\r\n") {
			return "", fmt.Errorf("%s holds a line break", k)
		}
		env.WriteString(k + "=" + v + "\n")
	}
	envFile := filepath.Join(work, "env")
	if err := os.WriteFile(envFile, []byte(env.String()), 0o600); err != nil {
		return "", err
	}

	// A container of this target that is already there gives up its place,
	// and its port goes to the new one.
	publish := s.Creds.Lookup(t.Name, KeyDockerPublish)
	if publish == "" {
		publish = "127.0.0.1:"
		if old, err := dockerRun(ctx, "port", name, entryPort+"/tcp"); err == nil && old != "" {
			publish = strings.SplitN(old, "\n", 2)[0]
		}
	}
	if !strings.Contains(publish, ":") {
		return "", fmt.Errorf("NSHC_DOCKER_PUBLISH must be <address>:<port>, got %q", publish)
	}
	dockerRun(ctx, "rm", "--force", name)
	if _, err := dockerRun(ctx, append(run, "--publish", publish+":"+entryPort, "--env-file", envFile, name)...); err != nil {
		return "", err
	}
	bound, err := dockerRun(ctx, "port", name, entryPort+"/tcp")
	if err != nil {
		return "", err
	}
	_, port, err := net.SplitHostPort(strings.SplitN(bound, "\n", 2)[0])
	if err != nil {
		return "", fmt.Errorf("container %s runs, but docker reports no published port (%q)", name, bound)
	}
	origin := s.Creds.Lookup(t.Name, KeyDockerOrigin)
	if origin == "" {
		origin = "http://127.0.0.1:" + port
	}
	s.Log(fmt.Sprintf("container %s runs, published on port %s", name, port))
	return strings.TrimRight(origin, "/"), nil
}

func (docker) SwitchRoute(context.Context, *Project, *project.Target) error { return ErrNotBuiltIn }

func (docker) Resources(_ context.Context, s *Project, t *project.Target) ([]string, error) {
	where := "the local nshc-pg container"
	if s.Creds.Lookup(t.Name, KeyPGURL) != "" {
		where = "the server of NSHC_PG_URL"
	}
	return []string{
		fmt.Sprintf("PostgreSQL database %s on %s", t.Locator, where),
		fmt.Sprintf("its entry role %s, if there is one", backend.EntryRoleName(t.Locator)),
		fmt.Sprintf("container %s and its image", containerName(s, t)),
	}, nil
}

func (p docker) Destroy(ctx context.Context, s *Project, t *project.Target) error {
	name := containerName(s, t)
	if _, err := exec.LookPath("docker"); err == nil {
		for _, args := range [][]string{{"rm", "--force", name}, {"rmi", "--force", name}} {
			if _, err := dockerRun(ctx, args...); err != nil && !strings.Contains(err.Error(), "No such") {
				return err
			}
		}
	}
	url, err := p.adminURL(ctx, s, t.Name)
	if err != nil {
		return err
	}
	if err := backend.DropPGDatabase(ctx, url, t.Locator); err != nil {
		return err
	}
	if pwFile, err := stateFile(s, "entry-"+t.Name+".pw"); err == nil {
		_ = os.Remove(pwFile)
	}
	return backend.DropPGRole(ctx, url, backend.EntryRoleName(t.Locator))
}
