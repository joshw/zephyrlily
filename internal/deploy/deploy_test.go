package deploy

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// stubBinary stands in for a Linux zlily; --binary skips the platform check,
// so its contents do not matter.
func stubBinary(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "zlily")
	if err := os.WriteFile(p, []byte("not really an elf"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func generate(t *testing.T, mutate func(*Options)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "deploy")
	opts := Options{
		Domain:     "lily.example.org",
		Email:      "you@example.org",
		LilyAddr:   "rpi.lily.org:7777",
		Dir:        dir,
		BinaryPath: stubBinary(t),
		Out:        io.Discard,
	}
	if mutate != nil {
		mutate(&opts)
	}
	if err := Run(opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return dir
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGeneratesDeployment(t *testing.T) {
	dir := generate(t, nil)

	for _, f := range []string{"Dockerfile", "docker-compose.yml", "README.md", "zlily", "letsencrypt/acme.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}

	compose := read(t, dir, "docker-compose.yml")
	// The Host rule needs Traefik's backticks; losing them to Go's template
	// escaping would produce a router that never matches.
	if !strings.Contains(compose, "Host(`lily.example.org`)") {
		t.Errorf("Host rule missing or unquoted:\n%s", compose)
	}
	if !strings.Contains(compose, "--lily=rpi.lily.org:7777") {
		t.Error("the Lily server is not pinned in the compose command")
	}
	// Rate limiting is keyed on the client address, which is only correct
	// behind the proxy if this is set.
	if !strings.Contains(compose, "--behind-proxy") {
		t.Error("--behind-proxy missing; rate limiting would key on Traefik's address")
	}
	if !strings.Contains(compose, "docker.sock:ro") {
		t.Error("the Docker socket should be mounted read-only")
	}
}

func TestACMEFileIsPrivateAndPreserved(t *testing.T) {
	dir := generate(t, nil)
	acme := filepath.Join(dir, "letsencrypt", "acme.json")

	fi, err := os.Stat(acme)
	if err != nil {
		t.Fatal(err)
	}
	// Traefik refuses to use a world-readable acme.json.
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("acme.json mode = %o, want 600", perm)
	}

	// Re-running a deployment must not discard issued certificates: doing so
	// would re-request them and run into Let's Encrypt's rate limit.
	if err := os.WriteFile(acme, []byte(`{"certificates":"pretend"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(Options{
		Domain: "lily.example.org", Email: "you@example.org",
		LilyAddr: "rpi.lily.org:7777", Dir: dir,
		BinaryPath: stubBinary(t), Out: io.Discard,
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "letsencrypt/acme.json"); !strings.Contains(got, "pretend") {
		t.Error("re-running the deployment destroyed the existing certificates")
	}
}

func TestStagingSelectsTheStagingCA(t *testing.T) {
	off := read(t, generate(t, nil), "docker-compose.yml")
	if strings.Contains(off, "acme-staging") {
		t.Error("staging CA used without --staging")
	}
	on := read(t, generate(t, func(o *Options) { o.Staging = true }), "docker-compose.yml")
	if !strings.Contains(on, "acme-staging-v02.api.letsencrypt.org") {
		t.Error("--staging did not select the staging CA")
	}
}

func TestOptionalLimitsAreOmittedWhenUnset(t *testing.T) {
	off := read(t, generate(t, nil), "docker-compose.yml")
	if strings.Contains(off, "--max-sessions") || strings.Contains(off, "--auth-max-failures") {
		t.Error("unset limits should be left out so zlily's own defaults apply")
	}
	on := read(t, generate(t, func(o *Options) { o.MaxSessions = 32; o.AuthMaxFailures = 3 }), "docker-compose.yml")
	if !strings.Contains(on, "--max-sessions=32") || !strings.Contains(on, "--auth-max-failures=3") {
		t.Errorf("configured limits not passed through:\n%s", on)
	}
}

func TestValidationRejectsBadInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{
		{"no domain", Options{Email: "a@b.c", LilyAddr: "h:1"}, "--domain"},
		{"no email", Options{Domain: "d.example", LilyAddr: "h:1"}, "--email"},
		{"no lily", Options{Domain: "d.example", Email: "a@b.c"}, "--lily"},
		// A URL where a hostname belongs produces a router rule that silently
		// never matches, which is a miserable thing to debug through Traefik.
		{"domain is a URL", Options{Domain: "https://d.example", Email: "a@b.c", LilyAddr: "h:1"}, "bare hostname"},
		{"domain has a port", Options{Domain: "d.example:443", Email: "a@b.c", LilyAddr: "h:1"}, "bare hostname"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Out = io.Discard
			err := Run(tc.opts)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// Compose is invoked as `docker compose` on hosts with the CLI plugin and as
// `docker-compose` on hosts with the older standalone binary. Assuming the
// former yields "unknown shorthand flag: 'd'" from the docker CLI, which does
// not read as "Compose is not installed the way you expected".
func TestComposeCommandFindsWhateverIsInstalled(t *testing.T) {
	cmd, err := composeCommand()
	if err != nil {
		// A host with neither must say so usefully, not blame a flag.
		msg := err.Error()
		for _, want := range []string{"docker compose", "docker-compose", "written but not started"} {
			if !strings.Contains(msg, want) {
				t.Errorf("the message does not mention %q:\n%s", want, msg)
			}
		}
		return
	}

	if len(cmd) == 0 {
		t.Fatal("no error, but no command either")
	}
	switch {
	case len(cmd) == 2 && cmd[0] == "docker" && cmd[1] == "compose":
	case len(cmd) == 1 && strings.Contains(cmd[0], "docker-compose"):
	default:
		t.Errorf("unexpected compose command: %q", cmd)
	}

	// Whatever it picked must actually run, or the deployment fails at the
	// last step having already written everything.
	if err := exec.Command(cmd[0], append(cmd[1:], "version")...).Run(); err != nil {
		t.Errorf("composeCommand chose %q, which does not run: %v", cmd, err)
	}
}

// The directory placeholder must not survive into what the user reads.
func TestComposeErrorNamesTheRealDirectory(t *testing.T) {
	msg := strings.ReplaceAll(
		"no Docker Compose found ... cd "+composeHint+" && docker compose up -d --build",
		composeHint, "zlily-deploy")
	if strings.Contains(msg, composeHint) {
		t.Error("the placeholder was not substituted")
	}
	if !strings.Contains(msg, "cd zlily-deploy") {
		t.Errorf("the real directory is missing:\n%s", msg)
	}
}

// The reverse proxy must be pinned. A floating `traefik` tag resolves to
// whatever the host already has cached, and a host that has run Traefik before
// may well have a version old enough to speak Docker API 1.24 — which a
// current daemon refuses outright:
//
//	Provider connection error ... client version 1.24 is too old.
//	Minimum supported API version is 1.44
//
// Traefik then registers no routers and answers every request with 404, which
// looks like a routing mistake rather than a stale image.
func TestTraefikImageIsPinned(t *testing.T) {
	compose := read(t, generate(t, nil), "docker-compose.yml")

	m := regexp.MustCompile(`(?m)^\s*image:\s*(traefik\S*)\s*$`).FindStringSubmatch(compose)
	if m == nil {
		t.Fatalf("no traefik image line found:\n%s", compose)
	}
	image := m[1]
	if !strings.Contains(image, ":") {
		t.Errorf("the traefik image is unpinned (%q); it will resolve to whatever is cached", image)
	}
	if strings.HasSuffix(image, ":latest") {
		t.Errorf("the traefik image is pinned to :latest (%q), which is not a pin", image)
	}
	if !regexp.MustCompile(`^traefik:v\d+\.\d+\.\d+$`).MatchString(image) {
		t.Errorf("expected traefik pinned to an exact version, got %q", image)
	}
}

// docker-compose 1.x against a current Docker daemon dies in a Python
// traceback when it replaces an existing container, because it reads a field
// (ContainerConfig) that recent Docker Engine no longer returns. Nothing in
// the deployment causes it and nothing in it can avoid it, so a failure on
// that path has to at least name it.
func TestLegacyComposeFailureIsExplained(t *testing.T) {
	note := legacyComposeNote([]string{"/usr/bin/docker-compose"}, "zlily-deploy")
	if note == "" {
		t.Fatal("no explanation for a failure under the standalone docker-compose")
	}
	for _, want := range []string{
		"ContainerConfig",                 // the error they will have seen
		"docker-compose down",             // what unblocks them now
		"cd zlily-deploy",                 // in the right directory
		"docs.docker.com/compose/install", // and how to stop hitting it
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the note does not mention %q:\n%s", want, note)
		}
	}

	// The plugin does not have this problem; saying so would be noise.
	if n := legacyComposeNote([]string{"docker", "compose"}, "zlily-deploy"); n != "" {
		t.Errorf("explained a legacy failure for the plugin:\n%s", n)
	}
}

// With no Dir, the deployment goes in ./zlily-deploy (here, the scratch
// directory TestMain runs the tests from).
func TestDefaultDirectory(t *testing.T) {
	t.Cleanup(func() { _ = os.RemoveAll("zlily-deploy") })
	var out strings.Builder
	err := Run(Options{
		Domain:     "lily.example.org",
		Email:      "you@example.org",
		LilyAddr:   "rpi.lily.org:7777",
		BinaryPath: stubBinary(t),
		Out:        &out,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range []string{"Dockerfile", "docker-compose.yml", "README.md", "zlily", "letsencrypt/acme.json"} {
		if _, err := os.Stat(filepath.Join("zlily-deploy", f)); err != nil {
			t.Errorf("missing zlily-deploy/%s: %v", f, err)
		}
	}
	if !strings.Contains(out.String(), "cd zlily-deploy && docker compose up -d --build") {
		t.Errorf("next-step hint names the wrong directory:\n%s", out.String())
	}
}
