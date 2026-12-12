package provisioning

import (
	"os"
	"runtime"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// LocalMachine is the machine sync and status run on, for the `env:` and `os:`
// entries of `requires`: the environment of this process and runtime.GOOS. Only
// client code calls it. The server never does: it does not know a client's
// machine, so its ProjectOptions carries none and such a requirement is
// unverified there (contract.MachineUnknownCause).
func LocalMachine() *contract.Machine {
	return &contract.Machine{Env: os.LookupEnv, GOOS: runtime.GOOS}
}
