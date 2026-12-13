//go:build race

package mcpserver

// raceEnabled says the test binary runs under the race detector, whose slowdown
// makes a timing test meaningless.
const raceEnabled = true
