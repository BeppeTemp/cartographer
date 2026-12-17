package mcpexec

import (
	"context"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// revealDeps wraps fakeDeps: it counts the secret_resolve calls that reveal and
// can move every target at the moment of the first one.
type revealDeps struct {
	*fakeDeps
	reveals     int
	calls       int
	moveOnFirst bool
}

func (r *revealDeps) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	if tool == "secret_resolve" {
		r.calls++
		if args["reveal"] == true {
			r.reveals++
			if r.moveOnFirst && r.reveals == 1 {
				r.fakeDeps.targets = map[string]string{"services/svc#TOKEN": "secrets/elsewhere.sops.yaml#/root"}
			}
		}
	}
	return r.fakeDeps.Call(ctx, tool, args)
}

// kcDeps gives a fake the keychain reader, so no OS tool is run.
type kcDeps struct {
	*revealDeps
	val string
}

func (k kcDeps) Read(context.Context, string, string) (string, error) { return k.val, nil }

const tokenRefEntry = "${secret:services/svc#TOKEN}"

func runEnvDeps() *revealDeps {
	d := newDeps(stdioDesc)
	d.tokenEnv = "CARTOGRAPHER_TOKENS"
	d.env = []string{"HOME=/h", "USER=user", "LC_ALL=C", "HOST_VAR=hv", "BASH_ENV=/tmp/x", "ENV=/tmp/y", "LD_PRELOAD=/tmp/p.so",
		"DYLD_INSERT_LIBRARIES=/tmp/q", "PATH=/caller/bin", "CARTOGRAPHER_TOKENS=tok-abc", "UNDECLARED=1"}
	d.binding = contract.SecretBinding(map[string]string{"services/svc#TOKEN": defaultTarget("services/svc#TOKEN")})
	return &revealDeps{fakeDeps: d}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

// AC-secrets-run-28
func TestResolveEnvBuildsTheEnvironment(t *testing.T) {
	d := runEnvDeps()
	l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{
		{Name: "API_TOKEN", Value: tokenRefEntry}, {Name: "HOSTV", Value: "${HOST_VAR}"}, {Name: "MODE", Value: "fast"}})
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(l.Env)
	want := map[string]string{"HOME": "/acct", "USER": "acct", "LOGNAME": "acct", "LC_ALL": "C", "PATH": runDefaultPath, "API_TOKEN": planted, "HOSTV": "hv", "MODE": "fast"}
	if len(got) != len(want) || len(l.Env) != len(want) {
		t.Fatalf("env = %v", l.Env)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"BASH_ENV", "ENV", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "CARTOGRAPHER_TOKENS", "UNDECLARED", "HOST_VAR"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s reached the child", k)
		}
	}
	if len(l.Secrets) != 1 || l.Secrets[0] != planted {
		t.Errorf("Secrets = %d values; a ${VAR} value must not be masked", len(l.Secrets))
	}
	if strings.Contains(l.String(), planted) || strings.Contains(l.GoString(), planted) {
		t.Error("the launch prints a value")
	}
}

func TestResolveEnvEntryWinsOverTheDefaultPath(t *testing.T) {
	l, err := ResolveEnv(context.Background(), runEnvDeps(), "kb-a", "skill/tool", []EnvEntry{{Name: "PATH", Value: "/opt/x"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := 0; envMap(l.Env)["PATH"] != "/opt/x" {
		t.Fatalf("PATH = %q", envMap(l.Env)["PATH"])
	} else {
		for _, e := range l.Env {
			if strings.HasPrefix(e, "PATH=") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("PATH appears %d times", n)
		}
	}
}

func TestResolveEnvRefusesNamesThatLoadCode(t *testing.T) {
	for _, n := range []string{"BASH_ENV", "ENV", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "CARTOGRAPHER_TOKENS", "1BAD", ""} {
		d := runEnvDeps()
		_, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "OK", Value: tokenRefEntry}, {Name: n, Value: "x"}})
		if err == nil {
			t.Errorf("%q was accepted", n)
		}
		if d.calls != 0 {
			t.Errorf("%q: a secret call was made before the refusal", n)
		}
	}
	if _, err := ResolveEnv(context.Background(), runEnvDeps(), "kb-a", "skill/tool", []EnvEntry{{Name: "A", Value: "1"}, {Name: "A", Value: "2"}}); err == nil {
		t.Error("a duplicate name was accepted")
	}
}

// AC-secrets-run-29
func TestResolveEnvChecksTheTargetsBeforeAnyReveal(t *testing.T) {
	entries := []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}}
	for name, mutate := range map[string]func(*revealDeps){
		"moved target": func(d *revealDeps) {
			d.targets = map[string]string{"services/svc#TOKEN": "secrets/elsewhere.sops.yaml#/root"}
		},
		"empty binding": func(d *revealDeps) { d.binding = "" },
	} {
		d := runEnvDeps()
		mutate(d)
		l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", entries)
		if err == nil || l != nil {
			t.Fatalf("%s: err=%v launch=%v", name, err, l)
		}
		if d.reveals != 0 {
			t.Fatalf("%s: %d call(s) with reveal before the refusal", name, d.reveals)
		}
		if !strings.Contains(err.Error(), "cartographer approve skill tool --kb kb-a") || strings.Contains(err.Error(), planted) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// AC-secrets-run-29
func TestResolveEnvDiscardsAValueWhoseTargetMovedBetweenTheReads(t *testing.T) {
	d := runEnvDeps()
	d.moveOnFirst = true
	l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}})
	if err == nil || l != nil {
		t.Fatalf("a moved target was accepted: err=%v", err)
	}
	if d.reveals != 1 || strings.Contains(err.Error(), planted) {
		t.Fatalf("reveals=%d err=%v", d.reveals, err)
	}
}

// AC-secrets-run-30
func TestResolveEnvRefusesAShortValueByName(t *testing.T) {
	d := runEnvDeps()
	d.secrets["services/svc#TOKEN"] = "abcde"
	l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}})
	if err == nil || l != nil || !strings.Contains(err.Error(), "API_TOKEN") || strings.Contains(err.Error(), "abcde") {
		t.Fatalf("5 bytes: err=%v", err)
	}
	d.secrets["services/svc#TOKEN"] = "abcdef"
	if _, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}}); err != nil {
		t.Fatalf("6 bytes: %v", err)
	}
	// A keychain value is held to the same minimum.
	kc := kcDeps{runEnvDeps(), "short"}
	_, err = ResolveEnv(context.Background(), kc, "kb-a", "skill/tool", []EnvEntry{{Name: "PW", Value: "${keychain:svc-a/acct}"}})
	if err == nil || !strings.Contains(err.Error(), "PW") || strings.Contains(err.Error(), "short\"") {
		t.Fatalf("keychain 5 bytes: err=%v", err)
	}
	kc.val = "long-enough-value"
	l, err = ResolveEnv(context.Background(), kc, "kb-a", "skill/tool", []EnvEntry{{Name: "PW", Value: "${keychain:svc-a/acct}"}})
	if err != nil || len(l.Secrets) != 1 || l.Secrets[0] != kc.val {
		t.Fatalf("keychain: %v %v", err, l)
	}
}

func TestResolveEnvNeedsATokenEnver(t *testing.T) {
	type bare struct{ Deps }
	if _, err := ResolveEnv(context.Background(), bare{runEnvDeps()}, "kb-a", "skill/tool", nil); err == nil {
		t.Fatal("a Deps that is not a TokenEnver was accepted")
	}
}

func TestResolveEnvNeedsNoBindingWithoutReferences(t *testing.T) {
	d := runEnvDeps()
	d.binding = ""
	l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "HOSTV", Value: "${HOST_VAR}"}})
	if err != nil || d.calls != 0 || envMap(l.Env)["HOSTV"] != "hv" {
		t.Fatalf("err=%v calls=%d", err, d.calls)
	}
}

func TestResolveEnvNamesAnUnsetVariable(t *testing.T) {
	d := runEnvDeps()
	_, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "A", Value: "${NOT_SET}"}})
	if err == nil || !strings.Contains(err.Error(), "A") {
		t.Fatalf("unset variable: %v", err)
	}
}

func TestResolveEnvTokenRefusalGivesTheTokenReason(t *testing.T) {
	_, err := ResolveEnv(context.Background(), runEnvDeps(), "kb-a", "skill/tool", []EnvEntry{{Name: "CARTOGRAPHER_TOKENS", Value: "x"}})
	if err == nil || !strings.Contains(err.Error(), "carries the Cartographer token") || strings.Contains(err.Error(), "loads code") {
		t.Errorf("token refusal = %v", err)
	}
	_, err = ResolveEnv(context.Background(), runEnvDeps(), "kb-a", "skill/tool", []EnvEntry{{Name: "LD_PRELOAD", Value: "x"}})
	if err == nil || !strings.Contains(err.Error(), "loads code") {
		t.Errorf("loader refusal = %v", err)
	}
}
