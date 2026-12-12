package lint

import (
	"fmt"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// instructionsOnDemandThreshold is the size, in bytes, above which a short-form
// instructions.md is worth a look. It is above the scaffold `kb create` writes
// (736 bytes, kb.defaultInstructionsContent), so a new KB does not raise the
// observation; below it the cost of `block: full` is negligible. A fixed
// constant, not a setting (D907). TestInstructionsOnDemandScaffoldIsQuiet
// fails if the scaffold grows past it.
const instructionsOnDemandThreshold = 1024

// instructionsOnDemandObservation reports a KB whose instructions.md is in the
// short form (neither `block: full` nor `rules: locked`) and has a body over
// the threshold: that text reaches the agent only if it calls kb_guide. It
// reads the file through the reader the managed block uses, so what lint
// measures is what the block would carry, and it never guesses the language of
// the text: size only. An unreadable or missing file is an empty body.
func instructionsOnDemandObservation(k *kb.KB) []Finding {
	body, d := contract.KBInstructionsFile(k.Root)
	if d.Full || d.Locked || len(body) <= instructionsOnDemandThreshold {
		return nil
	}
	return []Finding{newObservation("instructions_binding_on_demand", Finding{
		Path: "instructions.md",
		Message: fmt.Sprintf("%d bytes of your instructions reach the agent only through kb_guide; "+
			"put <!-- cartographer: block: full --> on a leading line of instructions.md to keep the text in every session "+
			"(it joins the managed block, which status warns about above 16 KiB), or <!-- cartographer: rules: locked --> "+
			"when KBs that depend on this one must not override its keyed directives (it also keeps the text in the block)", len(body)),
		Artifact: true,
	})}
}
