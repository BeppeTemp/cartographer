package gitx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// AC-silent-remote-one-kb-2: a clone that receives nothing ends by itself,
// whatever its context.
func TestClone_ASilentRemoteEndsIt(t *testing.T) {
	clearSpeedLimit(t)
	old := CloneStall
	CloneStall = time.Second
	t.Cleanup(func() { CloneStall = old })

	done := make(chan error, 1)
	url := silentRemote(t)
	dest := filepath.Join(t.TempDir(), "clone")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // only ends a clone the stall limit failed to end
	go func() { done <- Clone(ctx, url, dest, "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1") }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the clone of a silent remote succeeded")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the clone of a silent remote did not end")
	}
}

// AC-silent-remote-one-kb-3: an operator's speed limit is not replaced.
func TestCloneEnv_AnOperatorsSpeedLimitWins(t *testing.T) {
	clearSpeedLimit(t)
	const remote = "https://git.example.com/kb-a.git"
	ours := []string{"GIT_HTTP_LOW_SPEED_LIMIT=1", "GIT_HTTP_LOW_SPEED_TIME=300"}
	env := cloneEnv(remote, nil)
	for _, kv := range ours {
		if !slices.Contains(env, kv) {
			t.Errorf("env lacks %s", kv)
		}
	}
	for _, theirs := range []string{"GIT_HTTP_LOW_SPEED_LIMIT=1000", "GIT_HTTP_LOW_SPEED_TIME=10"} {
		env := cloneEnv(remote, []string{theirs})
		for _, kv := range ours {
			if slices.Contains(env, kv) {
				t.Errorf("with %s set, env has %s", theirs, kv)
			}
		}
	}
}

// A limit in git config is an operator's too: the environment would override it.
func TestCloneEnv_ASpeedLimitInGitConfigWins(t *testing.T) {
	clearSpeedLimit(t)
	const remote = "https://git.example.com/kb-a.git"
	for _, key := range []string{"http.lowSpeedTime", "http.https://git.example.com.lowSpeedLimit"} {
		env := cloneEnv(remote, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=" + key, "GIT_CONFIG_VALUE_0=900"})
		if hasEnv(env, "GIT_HTTP_LOW_SPEED_TIME") || hasEnv(env, "GIT_HTTP_LOW_SPEED_LIMIT") {
			t.Errorf("with %s configured, env replaces it", key)
		}
	}
}

// clearSpeedLimit removes the two variables from the process environment for
// the test: an empty value would still count as set.
func clearSpeedLimit(t *testing.T) {
	t.Helper()
	for _, v := range []string{"GIT_HTTP_LOW_SPEED_LIMIT", "GIT_HTTP_LOW_SPEED_TIME"} {
		t.Setenv(v, "") // restores the value at cleanup
		if err := os.Unsetenv(v); err != nil {
			t.Fatal(err)
		}
	}
}
