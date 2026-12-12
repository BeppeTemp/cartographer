package provisioning

import (
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// InstructionsBlockWarnBytes is the size above which `status` and `sync` warn
// that the managed instructions block is big (D1182). The block is paid on
// every model call of every session; 16 KiB is about 4k tokens, the "few k" the
// brief rendering targets, with margin for a skill-rich KB. Not configurable.
const InstructionsBlockWarnBytes = 16 * 1024

// KBBlockSize is the bytes of one KB's region of the managed block.
type KBBlockSize struct {
	KB    string `json:"kb"`
	Bytes int    `json:"bytes"`
	// CuratedBytes is the part of the region that is the KB's curated
	// instructions.md (`block: full` or `rules: locked`); SkillsBytes the
	// "Skills: ..." line. The rest is the routing sentence and the maps. They
	// say which remedy applies to an over-size block.
	CuratedBytes int `json:"curated_bytes,omitempty"`
	SkillsBytes  int `json:"skills_bytes,omitempty"`
}

// InstructionsBlockSize is what MeasureInstructionsBlock found in a steering
// file. The zero value means no complete block.
type InstructionsBlockSize struct {
	// Bytes is the block as written, begin to end marker, markers included.
	Bytes int
	// KBs are the `cartographer:kb:<name>` regions, largest first.
	KBs []KBBlockSize
	// ReachKBs is the number of KBs the block's reach line stands for (read from
	// the line, which is no region) and ReachBytes the line's size: they are
	// counted apart from KBs, which holds only the regions, the KBs bound here.
	ReachKBs, ReachBytes int
}

// ApproxTokens is the block's size in tokens, bytes/4 rounded: an estimate, to
// be labelled approximate wherever it is shown.
func (s InstructionsBlockSize) ApproxTokens() int { return (s.Bytes + 2) / 4 }

// Over reports whether the block exceeds InstructionsBlockWarnBytes.
func (s InstructionsBlockSize) Over() bool { return s.Bytes > InstructionsBlockWarnBytes }

// MeasureInstructionsBlock measures the managed block of the steering file at
// path, with the same recognition by prefix as InstructionsBlockMarkers. A
// missing or unreadable file, or a block with no end marker, measures nothing
// and is not an error here: doctor reports a broken block. Read-only.
func MeasureInstructionsBlock(path string) InstructionsBlockSize {
	data, err := os.ReadFile(path)
	if err != nil {
		return InstructionsBlockSize{}
	}
	content := string(data)
	i := strings.Index(content, instructionsBlockBeginPrefix)
	if i < 0 {
		return InstructionsBlockSize{}
	}
	j := strings.Index(content[i:], instructionsBlockEnd)
	if j < 0 {
		return InstructionsBlockSize{}
	}
	block := content[i : i+j+len(instructionsBlockEnd)]
	size := InstructionsBlockSize{Bytes: len(block)}
	rest := block
	// outside is the block without its KB regions: where the reach line is.
	var outside strings.Builder
	for {
		b := strings.Index(rest, "<!-- cartographer:kb:")
		if b < 0 {
			break
		}
		line := rest[b:]
		nl := strings.IndexByte(line, '\n')
		if nl < 0 {
			break
		}
		marker := line[:nl]
		const suffix = ":begin -->"
		if !strings.HasSuffix(marker, suffix) {
			outside.WriteString(rest[:b+len("<!-- cartographer:kb:")])
			rest = rest[b+len("<!-- cartographer:kb:"):]
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(marker, "<!-- cartographer:kb:"), suffix)
		end := kbSectionEnd(name)
		e := strings.Index(line, end)
		outside.WriteString(rest[:b])
		if e < 0 {
			rest = line[nl:]
			continue
		}
		size.KBs = append(size.KBs, regionSize(name, line[:e+len(end)]))
		rest = line[e+len(end):]
	}
	outside.WriteString(rest)
	for _, l := range strings.Split(outside.String(), "\n") {
		if loc := contract.ReachPrefixPattern.FindStringSubmatchIndex(l); loc != nil && loc[0] == 0 {
			size.ReachKBs, _ = strconv.Atoi(l[loc[2]:loc[3]])
			size.ReachBytes = len(l)
			break
		}
	}
	sort.SliceStable(size.KBs, func(a, b int) bool { return size.KBs[a].Bytes > size.KBs[b].Bytes })
	return size
}

// regionSize measures one KB region and splits it into its curated text, its
// skill list and the rest. The curated text starts at the scope sentence that
// generateKBInstructions writes before it, so the skill list is looked for only
// above that point.
func regionSize(name, region string) KBBlockSize {
	out := KBBlockSize{KB: name, Bytes: len(region)}
	head := region
	if i := strings.Index(region, "\n"+contract.ScopeSentencePrefix); i >= 0 {
		out.CuratedBytes = len(region) - i
		head = region[:i]
	}
	if i := strings.Index(head, "\nSkills: "); i >= 0 {
		line := head[i+1:]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl+1]
		}
		out.SkillsBytes = len(line)
	}
	return out
}
