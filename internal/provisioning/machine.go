package provisioning

import (
	"os"
	"os/exec"
	"runtime"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// LocalMachine is the machine sync and status run on, for the `env:`, `os:` and
// `bin:` entries of `requires`: the environment and PATH of this process and
// runtime.GOOS. Only
// client code calls it. The server never does: it does not know a client's
// machine, so its ProjectOptions carries none and such a requirement is
// unverified there (contract.MachineUnknownCause).
func LocalMachine() *contract.Machine {
	return &contract.Machine{Env: os.LookupEnv, GOOS: runtime.GOOS, HasBin: hasBin}
}

// hasBin must never run the file and never add a directory to PATH: the answer
// is about the PATH the agent's own scripts see. Any error is "not found",
// exec.ErrDot included: a sync runs in an arbitrary directory, and a file
// dropped there must not satisfy a requirement.
func hasBin(name string) bool {
	if !contract.ValidBinName(name) {
		return false
	}
	_, err := exec.LookPath(name)
	return err == nil
}
