package clientconfig_test

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

const commentedServerGroup = `# top of the file

# my server
server:
  # the team url
  url: http://h.example.com/mcp # inline
  my_note: keep # unknown
  token: ${WORK_TOKEN}
usage_scan: false
`

func realignOnce(t *testing.T, dir string) string {
	t.Helper()
	rep, _, err := clientconfig.RealignFile(dir, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(rep.Lines(), "\n")
}

// AC-client-multi-server-6
func TestRealign_ServerGroupBecomesList(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, commentedServerGroup)
	realignOnce(t, dir)
	got := readFile(t, clientconfig.Path(dir))
	for _, want := range []string{"# my server\nservers:\n", "- name: cartographer\n", "    # the team url\n    url: http://h.example.com/mcp # inline\n    my_note: keep # unknown\n", "    token: ${WORK_TOKEN}\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if hasKey(got, "server") {
		t.Errorf("server: survived:\n%s", got)
	}
	if readFile(t, clientconfig.Path(dir)+".bak-1.0.0") != commentedServerGroup {
		t.Error("the backup is not the original")
	}
}

// AC-client-multi-server-8
func TestRealign_FlatServerKeysBecomeList(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server_url: http://h.example.com/mcp\nserver_name: work\nauth: true\ntoken: ${T}\nallow_insecure_http: true\n")
	realignOnce(t, dir)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := clientconfig.Server{URL: "http://h.example.com/mcp", Name: "work", Auth: true, Token: "${T}", AllowInsecureHTTP: true}
	if len(cfg.Servers) != 1 || cfg.Servers[0] != want || len(cfg.Warnings) != 0 {
		t.Errorf("servers = %+v, warnings %q\n%s", cfg.Servers, cfg.Warnings, readFile(t, clientconfig.Path(dir)))
	}
}

// AC-client-multi-server-7
func TestRealign_ServersFoldIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, commentedServerGroup)
	realignOnce(t, dir)
	first := readFile(t, clientconfig.Path(dir))
	rep, backup, err := clientconfig.RealignFile(dir, "2.0.0")
	if err != nil || !rep.Empty() || backup != "" || readFile(t, clientconfig.Path(dir)) != first {
		t.Errorf("second run: %v %q %v", rep.Lines(), backup, err)
	}
	if _, err := os.Stat(clientconfig.Path(dir) + ".bak-2.0.0"); !os.IsNotExist(err) {
		t.Errorf("a second backup: %v", err)
	}
}

func TestRealign_ServerListWithServerGroupLeftAlone(t *testing.T) {
	dir := t.TempDir()
	body := "servers:\n- {name: a, url: http://h1/mcp}\nserver: {url: http://h1/mcp, my_note: x}\n"
	writeConfigFile(t, dir, body)
	_, _, err := clientconfig.RealignFile(dir, "1.0.0")
	if err == nil || !strings.Contains(err.Error(), "keep servers:") {
		t.Errorf("err = %v", err)
	}
	if readFile(t, clientconfig.Path(dir)) != body {
		t.Error("the file changed")
	}
}

// AC-client-multi-server-9
func TestRealign_LiteralTokenFileStays0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits mean nothing on Windows")
	}
	for _, body := range []string{"server:\n  token: s3cr3t\n", "token: s3cr3t\n", "servers:\n- {url: http://h1/mcp, token: s3cr3t}\nlegacy_note: x\ntrust: true\n"} {
		dir := t.TempDir()
		writeConfigFile(t, dir, body)
		if err := os.Chmod(clientconfig.Path(dir), 0o644); err != nil {
			t.Fatal(err)
		}
		realignOnce(t, dir)
		for _, p := range []string{clientconfig.Path(dir), clientconfig.Path(dir) + ".bak-1.0.0"} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%q: %s: %v %v", body, p, fi, err)
			}
		}
	}
}

// AC-client-multi-server-9
func TestRealign_AnnouncementNamesNoToken(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server:\n  name: work\n  token: s3cr3t\n")
	got := realignOnce(t, dir)
	if strings.Contains(got, "s3cr3t") || strings.Count(got, "servers:") != 1 || !strings.Contains(got, "now a one-entry servers: list (name work)") {
		t.Errorf("announcement = %q", got)
	}
}

func TestRealign_BackupHoldsOriginalBytes(t *testing.T) {
	dir := t.TempDir()
	body := "server_url: http://h.example.com/mcp\r\n# odd   spacing\r\n"
	writeConfigFile(t, dir, body)
	realignOnce(t, dir)
	if readFile(t, clientconfig.Path(dir)+".bak-1.0.0") != body {
		t.Error("the backup is not the original")
	}
}

// AC-client-multi-server-10
func TestSave_UnrealignedServerGroupFoldsInSameWrite(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, commentedServerGroup)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerName = "work"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, clientconfig.Path(dir))
	if hasKey(got, "server") || !strings.Contains(got, "servers:\n") || !strings.Contains(got, "name: work") || !strings.Contains(got, "my_note: keep") {
		t.Errorf("saved:\n%s", got)
	}
}

// AC-client-multi-server-10
func TestLoad_LegacyServerFormFallbackWarns(t *testing.T) {
	for _, body := range []string{commentedServerGroup, "server_url: http://h.example.com/mcp\ntoken: ${WORK_TOKEN}\n"} {
		dir := t.TempDir()
		writeConfigFile(t, dir, body)
		cfg, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Servers) != 1 || cfg.ServerURL != "http://h.example.com/mcp" || cfg.Token != "${WORK_TOKEN}" {
			t.Errorf("config = %+v", cfg.Servers)
		}
		if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "the next sync rewrites it into servers:") {
			t.Errorf("warnings = %q", cfg.Warnings)
		}
		if readFile(t, clientconfig.Path(dir)) != body {
			t.Error("Load wrote the file")
		}
	}
}

// The token of a file not yet rewritten, and the one a client of an earlier
// release reports, stay secrets after their keys left the table.
func TestLegacyServerTokenStaysSecret(t *testing.T) {
	for _, body := range []string{"server:\n  token: s3cr3t\n", "token: s3cr3t\n", "server: {token: s3cr3t}\nservers: [{url: http://h1/mcp}]\n"} {
		out, err := clientconfig.RedactYAML([]byte(body))
		if err != nil || strings.Contains(string(out), "s3cr3t") {
			t.Errorf("%q: %s %v", body, out, err)
		}
	}
	for _, key := range []string{"token", "server.token", "servers[].token"} {
		if !clientconfig.IsSecret(key) {
			t.Errorf("%s is not a secret", key)
		}
	}
}
