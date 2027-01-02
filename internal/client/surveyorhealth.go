package client

import (
	"time"

	"github.com/BeppeTemp/cartographer/internal/componentproto"
)

// HealthSurveyor is the failing Surveyor of one KB as /health reports it. Since
// is kept as text: a value this build cannot read must not fail the /health.
type HealthSurveyor struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Since string `json:"since,omitempty"`
}

// Failing reports whether there is something to show: a state this build does
// not know shows nothing.
func (s *HealthSurveyor) Failing() bool { return s != nil && s.State == "failing" }

// Label is "Failing since 9 Jan" in the local time zone, "Failing" when Since
// cannot be read.
func (s HealthSurveyor) Label() string {
	t, err := time.Parse(time.RFC3339, s.Since)
	if err != nil {
		return "Failing"
	}
	return "Failing since " + t.Local().Format("2 Jan")
}

// Sentence says what to do about the code. The code itself is never printed.
func (s HealthSurveyor) Sentence() string {
	switch s.Code {
	case componentproto.AlarmAuthRefused:
		return "The model API refused its key. Renew the key, then run the Surveyor again."
	case componentproto.AlarmModelUnreachable:
		return "It cannot reach the model API. Check the network and the model address in its config."
	}
	return "Its last runs failed. Run it by hand with --once to see why."
}
