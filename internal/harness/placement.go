package harness

import (
	"math/bits"
	"slices"
)

// Reach identifies which folder set a placement is solved over.
type Reach int

const (
	// ReachHome solves over global home skill folders.
	ReachHome Reach = iota
	// ReachProject solves over repository project skill folders.
	ReachProject
	// ReachCommands solves over home slash command folders.
	ReachCommands
	// ReachAgents solves over home subagent folders.
	ReachAgents
)

// Dirs returns the folders layout loads from at reach r.
func (r Reach) Dirs(layout Layout) []string {
	switch r {
	case ReachHome:
		return layout.SkillDirs
	case ReachProject:
		return layout.ProjectSkillDirs
	case ReachCommands:
		return layout.CommandDirs
	case ReachAgents:
		return layout.AgentDirs
	}
	return nil
}

// Solved is the placement solver's outcome for one skill, command, or subagent.
type Solved struct {
	Folders   []string
	SwitchOff map[Kind]struct{}
	StuckOn   map[Kind]struct{}
}

// Sees reports whether kind will see the item under this solved placement.
func (s Solved) Sees(kind Kind, present []Layout, reach Reach, own []string) bool {
	if _, off := s.SwitchOff[kind]; off {
		return false
	}
	for _, l := range present {
		if l.Kind != kind {
			continue
		}
		for _, d := range reach.Dirs(l) {
			if slices.Contains(s.Folders, d) || slices.Contains(own, d) {
				return true
			}
		}
	}
	return false
}

// SolvePlacement picks the best set of folders for one skill/command/subagent.
func SolvePlacement(
	present []Layout,
	wanted map[Kind]struct{},
	reach Reach,
	own []string,
	switchable func(Kind) bool,
) Solved {
	simple := simplePass(present, wanted, reach, own, switchable)
	if len(simple.StuckOn) == 0 && len(simple.SwitchOff) == 0 {
		return simple
	}
	best, ok := searchPlacement(present, wanted, reach, own, switchable)
	if ok && (len(best.StuckOn) < len(simple.StuckOn) ||
		(len(best.StuckOn) == len(simple.StuckOn) && len(best.SwitchOff) < len(simple.SwitchOff))) {
		return best
	}
	return simple
}

func placementReaders(present []Layout, reach Reach, dir string) map[Kind]struct{} {
	out := make(map[Kind]struct{})
	for _, l := range present {
		if slices.Contains(reach.Dirs(l), dir) {
			out[l.Kind] = struct{}{}
		}
	}
	return out
}

func finishPlacement(
	folders []string,
	present []Layout,
	wanted map[Kind]struct{},
	reach Reach,
	own []string,
	switchable func(Kind) bool,
) Solved {
	out := Solved{
		Folders:   folders,
		SwitchOff: make(map[Kind]struct{}),
		StuckOn:   make(map[Kind]struct{}),
	}
	reached := make(map[Kind]struct{})
	for _, d := range folders {
		for k := range placementReaders(present, reach, d) {
			if _, want := wanted[k]; !want {
				reached[k] = struct{}{}
			}
		}
	}
	for _, d := range own {
		for k := range placementReaders(present, reach, d) {
			if _, want := wanted[k]; !want {
				reached[k] = struct{}{}
			}
		}
	}
	for k := range reached {
		if switchable(k) {
			out.SwitchOff[k] = struct{}{}
		} else {
			out.StuckOn[k] = struct{}{}
		}
	}
	return out
}

func harnessBit(kind Kind) uint32 {
	if kind < 0 || kind >= 32 {
		return 0
	}
	return uint32(1) << uint(kind)
}

type placementScore [4]uint32

func scoreLess(a, b placementScore) bool {
	for i := range 4 {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func searchPlacement(
	present []Layout,
	wanted map[Kind]struct{},
	reach Reach,
	own []string,
	switchable func(Kind) bool,
) (Solved, bool) {
	var dirs []string
	for _, l := range present {
		for _, d := range reach.Dirs(l) {
			if !slices.Contains(dirs, d) && !slices.Contains(own, d) {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) > 16 {
		return Solved{}, false
	}

	readersOf := func(d string) uint32 {
		var m uint32
		for _, l := range present {
			if slices.Contains(reach.Dirs(l), d) {
				m |= harnessBit(l.Kind)
			}
		}
		return m
	}

	dirReaders := make([]uint32, len(dirs))
	for i, d := range dirs {
		dirReaders[i] = readersOf(d)
	}
	var ownReaders uint32
	for _, d := range own {
		ownReaders |= readersOf(d)
	}
	var wantedBits uint32
	for k := range wanted {
		wantedBits |= harnessBit(k)
	}
	unwanted := ^wantedBits

	var switchBits uint32
	for _, l := range present {
		if switchable(l.Kind) {
			switchBits |= harnessBit(l.Kind)
		}
	}

	type agentNeed struct {
		reads uint32
		owned uint32
	}
	var needs []agentNeed
	for _, l := range present {
		if _, ok := wanted[l.Kind]; !ok {
			continue
		}
		ldirs := reach.Dirs(l)
		if len(ldirs) == 0 {
			continue
		}
		var mask uint32
		var owned uint32
		for _, d := range ldirs {
			if idx := slices.Index(dirs, d); idx >= 0 {
				mask |= uint32(1) << uint(idx)
			} else if slices.Contains(own, d) {
				owned++
			}
		}
		needs = append(needs, agentNeed{reads: mask, owned: owned})
	}

	limit := uint32(1) << uint(len(dirs))
	hasBest := false
	var bestScore placementScore
	var bestMask uint32

	for mask := range limit {
		var twice uint32
		all := true
		for _, n := range needs {
			seen := uint32(bits.OnesCount32(n.reads&mask)) + n.owned // #nosec G115 -- OnesCount32 is in 0..32
			if seen == 0 {
				all = false
				break
			}
			twice += seen - 1
		}
		if !all {
			continue
		}
		reached := ownReaders
		for i, r := range dirReaders {
			if mask&(uint32(1)<<uint(i)) != 0 {
				reached |= r
			}
		}
		reached &= unwanted
		score := placementScore{
			uint32(bits.OnesCount32(reached &^ switchBits)), // #nosec G115 -- OnesCount32 is in 0..32
			uint32(bits.OnesCount32(reached & switchBits)),  // #nosec G115 -- OnesCount32 is in 0..32
			twice,
			uint32(bits.OnesCount32(mask)), // #nosec G115 -- OnesCount32 is in 0..32
		}
		if !hasBest || scoreLess(score, bestScore) {
			hasBest = true
			bestScore = score
			bestMask = mask
		}
	}
	if !hasBest {
		return Solved{}, false
	}
	var chosen []string
	for i, d := range dirs {
		if bestMask&(uint32(1)<<uint(i)) != 0 {
			chosen = append(chosen, d)
		}
	}
	return finishPlacement(chosen, present, wanted, reach, own, switchable), true
}

func simplePass(
	present []Layout,
	wanted map[Kind]struct{},
	reach Reach,
	own []string,
	switchable func(Kind) bool,
) Solved {
	unwantedReaders := func(dir string) map[Kind]struct{} {
		out := make(map[Kind]struct{})
		for k := range placementReaders(present, reach, dir) {
			if _, want := wanted[k]; !want {
				out[k] = struct{}{}
			}
		}
		return out
	}

	var folders []string
	for _, layout := range present {
		dirs := reach.Dirs(layout)
		if _, ok := wanted[layout.Kind]; !ok || len(dirs) == 0 {
			continue
		}
		covered := false
		for _, d := range dirs {
			if slices.Contains(folders, d) || slices.Contains(own, d) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		picked := ""
		for _, d := range dirs {
			if len(unwantedReaders(d)) == 0 {
				picked = d
				break
			}
		}
		if picked == "" {
			for _, d := range dirs {
				allSwitchable := true
				for k := range unwantedReaders(d) {
					if !switchable(k) {
						allSwitchable = false
						break
					}
				}
				if allSwitchable {
					picked = d
					break
				}
			}
		}
		if picked == "" {
			picked = dirs[0]
		}
		folders = append(folders, picked)
	}
	return finishPlacement(folders, present, wanted, reach, own, switchable)
}
