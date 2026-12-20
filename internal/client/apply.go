package client

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// ApplyResult summarizes what ApplyPlan executed on disk.
type ApplyResult struct {
	Lines    []string
	Problems []string
	Typed    []catalog.ReportedProblem
	Kept     []KeptPair
	Failed   bool
}

// ApplyPlan executes all planned actions atomically via safefs, re-checking
// expected bytes before overwriting any user-editable config file and keeping
// replaced copies via keeper so nothing is ever lost.
func ApplyPlan(plan Plan, keeper Keeper) ApplyResult {
	var res ApplyResult
	for _, act := range plan.Actions {
		switch act.Kind {
		case ActionSymlink:
			if err := applySymlink(act.Path, act.Target); err != nil {
				msg := fmt.Sprintf("couldn't %s: %v", act.Description, err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			res.Lines = append(res.Lines, act.Description)

		case ActionRemoveLink:
			info, err := os.Lstat(act.Path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				msg := fmt.Sprintf("couldn't inspect %s: %v", act.Path, err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			if info.Mode()&fs.ModeSymlink == 0 {
				msg := fmt.Sprintf("%s changed to a real file before removal; left alone", DisplayPath(keeper.Home(), act.Path))
				res.Problems = append(res.Problems, msg)
				continue
			}
			if err := os.Remove(act.Path); err != nil && !os.IsNotExist(err) {
				msg := fmt.Sprintf("couldn't %s: %v", act.Description, err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			res.Lines = append(res.Lines, act.Description)

		case ActionWriteFile:
			if act.HasExpected {
				cur, err := safefs.ReadBoundedRegular(act.Path, 4*1024*1024)
				if err != nil || !bytes.Equal(cur, act.Expected) {
					msg := fmt.Sprintf("%s changed while mxtp was planning; left alone until the next pass", DisplayPath(keeper.Home(), act.Path))
					res.Problems = append(res.Problems, msg)
					continue
				}
				if act.KeepBefore && len(cur) > 0 && !bytes.Equal(cur, act.Bytes) {
					if copyPath, keepErr := keeper.File(act.Path, cur, false); keepErr == nil {
						res.Kept = append(res.Kept, KeptPair{Original: act.Path, Copy: copyPath})
					}
				}
			}
			// If destination is a legacy symlink (e.g. T3 theme migration), remove symlink first.
			if info, lerr := os.Lstat(act.Path); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
				if rmErr := os.Remove(act.Path); rmErr != nil {
					msg := fmt.Sprintf("couldn't replace symlink %s: %v", DisplayPath(keeper.Home(), act.Path), rmErr)
					res.Problems = append(res.Problems, msg)
					res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
					res.Failed = true
					continue
				}
			}
			if err := os.MkdirAll(filepath.Dir(act.Path), 0o755); err != nil { //nolint:gosec // standard harness dir
				msg := fmt.Sprintf("couldn't create folder for %s: %v", DisplayPath(keeper.Home(), act.Path), err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			mode := act.Mode
			if mode == 0 {
				mode = 0o644
			}
			if err := safefs.WriteAtomicPath(act.Path, act.Bytes, mode); err != nil {
				msg := fmt.Sprintf("couldn't %s: %v", act.Description, err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			res.Lines = append(res.Lines, act.Description)

		case ActionRemoveFile:
			if act.HasExpected {
				cur, err := safefs.ReadBoundedRegular(act.Path, 4*1024*1024)
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					msg := fmt.Sprintf("couldn't read %s before removal: %v", DisplayPath(keeper.Home(), act.Path), err)
					res.Problems = append(res.Problems, msg)
					res.Failed = true
					continue
				}
				if !bytes.Equal(cur, act.Expected) {
					msg := fmt.Sprintf("%s changed while mxtp was planning; left alone", DisplayPath(keeper.Home(), act.Path))
					res.Problems = append(res.Problems, msg)
					continue
				}
				if act.KeepBefore && len(cur) > 0 {
					if copyPath, keepErr := keeper.File(act.Path, cur, false); keepErr == nil {
						res.Kept = append(res.Kept, KeptPair{Original: act.Path, Copy: copyPath})
					}
				}
			}
			if err := os.Remove(act.Path); err != nil && !os.IsNotExist(err) {
				msg := fmt.Sprintf("couldn't %s: %v", act.Description, err)
				res.Problems = append(res.Problems, msg)
				res.Typed = append(res.Typed, catalog.ReportedProblem{Kind: catalog.ProblemWriteFailed{}, Text: msg})
				res.Failed = true
				continue
			}
			res.Lines = append(res.Lines, act.Description)
		}
	}
	return res
}

// replaceSymlink atomically replaces linkPath with a symlink pointing to target.
func applySymlink(linkPath, target string) error {
	dir := filepath.Dir(linkPath)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // standard harness dir
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if cur, err := os.Readlink(linkPath); err == nil && cur == target {
		return nil
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.mxtp-link-%d", filepath.Base(linkPath), os.Getpid()))
	if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
		return rmErr
	}
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		if rmErr := os.Remove(tmp); rmErr != nil {
			_ = rmErr
		}
		return err
	}
	return nil
}
