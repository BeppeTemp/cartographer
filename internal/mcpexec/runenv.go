package mcpexec

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"regexp"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// EnvEntry is one `run_env` entry of a skill: a variable name and its value
// template (contract.RunEnvEntry, without the parsing's bookkeeping).
type EnvEntry struct {
	Name  string
	Value string
}

// EnvEntries converts parsed run_env entries, in their order.
func EnvEntries(in []contract.RunEnvEntry) []EnvEntry {
	out := make([]EnvEntry, len(in))
	for i, e := range in {
		out[i] = EnvEntry{Name: e.Name, Value: e.Value}
	}
	return out
}

// EnvLaunch is the environment of a skill script, ready to start it.
type EnvLaunch struct {
	// Env is built, never inherited: the allow-listed variables of the caller,
	// a fixed PATH and the entries. It is the only place a resolved value
	// lives, with Secrets.
	Env []string
	// Secrets are the resolved secret and keychain values to mask in the
	// script's output. A ${VAR} value is the person's own environment and is
	// not listed.
	Secrets []string

	names []string
}

// String and GoString keep a stray %v of an EnvLaunch from printing a value:
// only the variable names are shown.
func (l EnvLaunch) String() string   { return fmt.Sprintf("EnvLaunch{%s}", strings.Join(l.names, " ")) }
func (l EnvLaunch) GoString() string { return l.String() }

// MinSecretLen is the shortest resolved secret or keychain value a run
// accepts: a shorter one would be matched by chance in ordinary output, and
// masking it would tell the reader what it is (an equality oracle).
const MinSecretLen = 6

// runDefaultPath is the PATH of a script that does not set one.
const runDefaultPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// runAllowedEnv are the variables taken from the caller, by explicit list
// (HOME, USER and LOGNAME are on it only to be dropped: runIdentity sets them);
// LC_* is the one prefix. Everything else the caller's shell holds (a
// BASH_ENV, an LD_PRELOAD, the token variable) stays behind.
var runAllowedEnv = []string{"HOME", "USER", "LOGNAME", "LANG", "TERM", "TZ", "TMPDIR"}

// runIdentity is the home directory and login name of the user the process
// runs as, from the user database and never from the caller's environment:
// the caller is the agent, and a HOME it chose would make an approved tool
// read its configuration (a .curlrc, a .gitconfig credential helper, a .netrc)
// from a directory the agent wrote. A variable of a test.
var runIdentity = func() (home, name string, err error) {
	u, err := user.Current()
	if err != nil {
		return "", "", err
	}
	return u.HomeDir, u.Username, nil
}

var runEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// runForbiddenName mirrors the names the skill's frontmatter refuses (they load
// code into the child before the script runs), as a second wall here: the
// entries may come from a caller that did not parse them.
func runForbiddenName(name, tokenEnv string) bool {
	return name == "BASH_ENV" || name == "ENV" ||
		strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") ||
		(tokenEnv != "" && sameEnvKey(name, tokenEnv))
}

// runIdentityName is a variable runIdentity decides, never the caller.
func runIdentityName(name string) bool {
	return sameEnvKey(name, "HOME") || sameEnvKey(name, "USER") || sameEnvKey(name, "LOGNAME")
}

func runAllowedName(name string) bool {
	if strings.HasPrefix(name, "LC_") {
		return true
	}
	for _, a := range runAllowedEnv {
		if sameEnvKey(name, a) {
			return true
		}
	}
	return false
}

// approveSkillCommand names the command that approves skill <name> of kb, for
// an error message, with the same rule as approveCommand.
func approveSkillCommand(kb, name string) string {
	if SafeWord(kb) && SafeWord(name) {
		return fmt.Sprintf("`cartographer approve skill %s --kb %s`", name, kb)
	}
	return "`cartographer approve skill` (its name has characters a shell would read: no command is printed; see `cartographer approve --help`)"
}

// ResolveEnv builds the environment of a skill script from its approved
// run_env entries. approvalName is the approval's key, "skill/<name>".
//
// The order is the point. Every refusal that needs no value comes first: the
// entries are checked, then the targets of the secret references are asked
// without a reveal and compared with the binding the approval recorded. Only
// then are values read, and the read that reveals reports its target again: a
// target that moved between the two calls refuses the run and the value is
// dropped unprinted. A refusal returns no EnvLaunch: an environment is never
// resolved partially.
func ResolveEnv(ctx context.Context, d Deps, kb, approvalName string, entries []EnvEntry) (*EnvLaunch, error) {
	te, ok := d.(TokenEnver)
	if !ok {
		return nil, errors.New("run: this client cannot say which variable carries the Cartographer token, so it cannot keep it from the script")
	}
	tokenEnv := te.TokenEnv()
	name := strings.TrimPrefix(approvalName, "skill/")
	approve := approveSkillCommand(kb, name)
	res := &resolver{d: d, kb: kb, bound: map[string]string{}, tokenEnv: tokenEnv}

	seen := map[string]bool{}
	for _, e := range entries {
		switch {
		case !runEnvName.MatchString(e.Name):
			return nil, errors.New("run_env: an entry has no portable variable name")
		case tokenEnv != "" && sameEnvKey(e.Name, tokenEnv):
			return nil, fmt.Errorf("run_env[%s]: this variable carries the Cartographer token, which the script never receives, so it cannot be set", e.Name)
		case runForbiddenName(e.Name, tokenEnv):
			return nil, fmt.Errorf("run_env[%s]: this variable loads code into the script before it runs and cannot be set", e.Name)
		case seen[e.Name]:
			return nil, fmt.Errorf("run_env names %s twice", e.Name)
		}
		seen[e.Name] = true
	}
	home, login, err := runIdentity()
	if err != nil || home == "" || login == "" {
		return nil, errors.New("run: cannot tell the home directory and the user name of this account from the user database, and the caller's HOME is not used instead")
	}
	var refs []contract.SecretRef
	have := map[string]bool{}
	keychain := false
	for _, e := range entries {
		for _, r := range contract.SecretRefs(e.Value) {
			if !have[r.Key()] {
				have[r.Key()] = true
				refs = append(refs, r)
			}
		}
		keychain = keychain || len(contract.KeychainRefs(e.Value)) > 0
	}
	if keychain {
		if _, own := d.(KeychainReader); !own {
			if err := keychainSupported(); err != nil {
				return nil, fmt.Errorf("run_env: %w", err)
			}
		}
	}

	// One: the targets, with no value, against the approval.
	var want string
	if len(refs) > 0 {
		targets, err := Targets(ctx, d, kb, refs)
		if err != nil {
			return nil, err
		}
		want = contract.SecretBinding(targets)
		switch got := d.ApprovedBinding(kb, approvalName); {
		case got == "":
			return nil, fmt.Errorf("skill %s/%s: approved before its secret references were bound; approve again with %s", kb, name, approve)
		case got != want:
			return nil, fmt.Errorf("skill %s/%s: secret references changed; approve again (%s)", kb, name, approve)
		}
	}

	// Two: the values, reading the target again with each.
	resolved := make([]string, len(entries))
	for i, e := range entries {
		before := len(res.secrets)
		v, err := res.expand(ctx, e.Value)
		if err != nil {
			return nil, fmt.Errorf("run_env[%s]: %s", e.Name, scrub(client.Escape(err.Error()), res.secrets))
		}
		// Three: a value too short to mask is refused by its variable's name.
		for _, s := range res.secrets[before:] {
			// The writer also masks the value without its trailing CR and LF:
			// that form is what must clear the minimum, or "ab\n\n\n\n" would
			// mask a 2-byte string.
			if len(s) < MinSecretLen || len(strings.TrimRight(s, "\r\n")) < MinSecretLen {
				return nil, fmt.Errorf("run_env[%s]: a resolved value is shorter than %d bytes and cannot be masked in the output", e.Name, MinSecretLen)
			}
		}
		resolved[i] = v
	}
	if len(refs) > 0 && contract.SecretBinding(res.bound) != want {
		// The values are in res and go out of scope here: nothing was written.
		return nil, fmt.Errorf("skill %s/%s: a secret reference changed target while it was being read; approve again (%s)", kb, name, approve)
	}

	// Four: the environment is built.
	var env []string
	set := func(k, v string) {
		for i, e := range env {
			if ek, _, _ := strings.Cut(e, "="); sameEnvKey(ek, k) {
				env = append(env[:i], env[i+1:]...)
				break
			}
		}
		env = append(env, k+"="+v)
	}
	for _, e := range d.Environ() {
		k, v, _ := strings.Cut(e, "=")
		if runAllowedName(k) && !runIdentityName(k) && !runForbiddenName(k, tokenEnv) {
			set(k, v)
		}
	}
	set("PATH", runDefaultPath)
	set("HOME", home)
	set("USER", login)
	set("LOGNAME", login)
	for i, e := range entries {
		set(e.Name, resolved[i])
	}
	out := &EnvLaunch{Env: env, Secrets: dedupe(res.secrets)}
	for _, e := range entries {
		out.names = append(out.names, e.Name)
	}
	return out, nil
}

// scrub removes every resolved value from text.
func scrub(text string, values []string) string {
	for _, v := range values {
		if v != "" {
			text = strings.ReplaceAll(text, v, redactedText)
		}
	}
	return text
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
