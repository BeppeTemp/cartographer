package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
)

func tokenFileConfig(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("CARTOGRAPHER_TOKENS", "")
	t.Setenv("CARTOGRAPHER_AUTH", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSecretFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// AC-token-files-2 and AC-token-files-16: a token file that cannot be used
// stops the start, for an HTTP server with auth on, a stdio one and auth: off.
func TestStartRefusesAnUnusableTokenFile(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"unreadable": filepath.Join(dir, "absent"),
		"empty":      writeSecretFile(t, dir, "empty", "\n"),
		"too_long":   writeSecretFile(t, dir, "long", strings.Repeat("s", 4097)),
		"bad_format": writeSecretFile(t, dir, "spaced", "sekret value"),
	}
	heads := map[string]string{
		"http auth on": "http: \"127.0.0.1:9090\"\nauth:\n  mode: \"on\"\n",
		"stdio":        "auth:\n  mode: auto\n",
		"auth off":     "http: \"127.0.0.1:9090\"\nauth:\n  mode: \"off\"\n",
	}
	for class, p := range cases {
		for hname, head := range heads {
			t.Run(class+"/"+hname, func(t *testing.T) {
				cfgPath := tokenFileConfig(t, head+"  tokens:\n    - {id: ci, token_file: '"+p+"'}\n")
				_, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, cfgPath)
				if err == nil {
					t.Fatal("the start must fail")
				}
				msg := err.Error()
				if !strings.Contains(msg, `"ci"`) || !strings.Contains(msg, class) {
					t.Errorf("error = %v, want the entry and %q", err, class)
				}
				if !strings.Contains(msg, p) || !strings.Contains(msg, config.TokenFileRule(class)) {
					t.Errorf("error = %v, want the file and the rule", err)
				}
				if strings.Contains(msg, "sekret") || strings.Contains(msg, "ssss") {
					t.Errorf("content in the error: %v", err)
				}
			})
		}
	}
}

// AC-token-files-3: a token file (trailing newline, through a symlink) gives
// the very ScopedToken an inline token with the same fields gives.
func TestTokenFileEntryResolvesLikeTheInlineOne(t *testing.T) {
	dir := t.TempDir()
	target := writeSecretFile(t, dir, "real", "tok-file-0123456789\n")
	p := target
	if runtime.GOOS != "windows" {
		p = filepath.Join(dir, "link")
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	rest := "      scopes: [kb:kb-a:r]\n      kind: client\n      expires_at: \"2099-01-01T00:00:00Z\"\n"
	head := "http: \"127.0.0.1:9090\"\nauth:\n  mode: \"on\"\n  tokens:\n"
	fileCfg, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, tokenFileConfig(t, head+"    - id: ci\n      token_file: '"+p+"'\n"+rest))
	if err != nil {
		t.Fatal(err)
	}
	inlineCfg, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, tokenFileConfig(t, head+"    - id: ci\n      token: tok-file-0123456789\n"+rest))
	if err != nil {
		t.Fatal(err)
	}
	got := scopedTokensWithRoles(fileCfg.Auth.Tokens, fileCfg.Auth.Roles)
	want := scopedTokensWithRoles(inlineCfg.Auth.Tokens, inlineCfg.Auth.Roles)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("token file entry = %+v\ninline entry     = %+v", got, want)
	}
	store := auth.NewScopedTokenStore(got).RequireAuth()
	if pr, ok := store.Validate("tok-file-0123456789"); !ok || pr != "ci" {
		t.Errorf("Validate = %+v %v", pr, ok)
	}
}

// AC-token-files-17: inside credentials_dir only a *.auth-token name is allowed.
func TestTokenFileInTheCredentialsDirectoryNeedsTheSuffix(t *testing.T) {
	creds := t.TempDir()
	writeSecretFile(t, creds, "default.token", "tok-0123456789")
	writeSecretFile(t, creds, "ci.auth-token", "tok-0123456789")
	load := func(name string) error {
		cfgPath := tokenFileConfig(t, "http: \"127.0.0.1:9090\"\ncredentials_dir: '"+creds+"'\nauth:\n  mode: \"on\"\n  tokens:\n    - {id: ci, token_file: '"+filepath.Join(creds, name)+"'}\n")
		_, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, cfgPath)
		return err
	}
	if err := load("ci.auth-token"); err != nil {
		t.Errorf("ci.auth-token refused: %v", err)
	}
	if err := load("default.token"); err == nil || !strings.Contains(err.Error(), "auth-token") {
		t.Errorf("default.token: err = %v, want a start error naming the suffix", err)
	}
}

// AC-token-files-18: the state the start seeds is the one the first reload
// keeps: a file bad by then keeps the started token and the rest applies.
func TestFirstReloadWithABadTokenFileKeepsTheStartedToken(t *testing.T) {
	dir := t.TempDir()
	p := writeSecretFile(t, dir, "ci-token", "tok-started-0123456789\n")
	head := "http: \"127.0.0.1:9090\"\nauth:\n  mode: \"on\"\n  tokens:\n    - {id: ci, token_file: '" + p + "', scopes: [kb:kb-a:r]}\n"
	cfgPath := tokenFileConfig(t, head)
	state := config.NewTokenFileState()
	if _, err := loadServeConfigState(serveFlagSet(), config.FlagOverrides{}, cfgPath, false, state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(head+"    - {id: extra, token: tok-extra-0123456789, scopes: [kb:kb-a:r]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := reloadLog(t)
	cfg, err := loadServeConfigState(serveFlagSet(), config.FlagOverrides{}, cfgPath, true, state)
	if err != nil {
		t.Fatalf("the reload must apply with the file kept: %v", err)
	}
	store := auth.NewScopedTokenStore(scopedTokensWithRoles(cfg.Auth.Tokens, cfg.Auth.Roles)).RequireAuth()
	if _, ok := store.Validate("tok-started-0123456789"); !ok {
		t.Error("the started token was lost")
	}
	if _, ok := store.Validate("tok-extra-0123456789"); !ok {
		t.Error("the rest of the reload was not applied")
	}
	if res := state.Results(); len(res) != 1 || !res[0].Kept || res[0].Class != config.TokenFileEmpty {
		t.Errorf("results = %+v, want the entry kept for an empty file", res)
	}
	if out := buf.String(); strings.Contains(out, "tok-started") || strings.Contains(out, p) {
		t.Errorf("log = %q", out)
	}
}
