package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	switchBlocking   = "blocking" // the global switch
	switchListPrefix = "list-"    // followed by the list name in lower case

	// how often a target file that does not match the state is written again
	retryInterval = time.Minute
)

// switchState is what was asked of a switch. It is saved to the state file, the
// zero value is "on".
type switchState struct {
	Paused bool      `json:"paused"`
	Until  time.Time `json:"until,omitzero"` // end of the pause, zero if it has none
	For    int64     `json:"for,omitzero"`   // length of that pause in seconds
	Order  string    `json:"order"`          // id of the last order applied
}

var (
	// serializes changes of the state and writes to the target file, which
	// happen from the reload loop, hass commands, orders and pause ends
	mergeMu sync.Mutex

	// all guarded by mergeMu
	blockState = map[string]switchState{} // by switch name
	// the paused flags the target file was last written for, or that need no
	// other content than it. nil until it is written
	appliedPaused map[string]bool
	// the paused flags the former run saved, nil if unknown
	formerPaused map[string]bool
	// lists without a cached file at the last write of the target file, by list name
	missingLists map[string]bool
	retryAt      time.Time

	now = time.Now
)

func listSwitch(listName string) string {
	return switchListPrefix + strings.ToLower(listName)
}

func switchNames() []string {
	names := []string{switchBlocking}
	for _, list := range cfgBlocklists {
		names = append(names, listSwitch(list.Name))
	}
	return names
}

// pausedLocked returns the paused flags of the state. mergeMu must be held.
func pausedLocked() map[string]bool {
	paused := map[string]bool{}
	for name, state := range blockState {
		paused[name] = state.Paused
	}
	return paused
}

// inForce reports whether the list belongs in the target file.
func inForce(paused map[string]bool, list listConfig) bool {
	return !paused[switchBlocking] && !paused[listSwitch(list.Name)]
}

// filePausedLocked returns the paused flags of what is in the target file, as far
// as known. mergeMu must be held.
func filePausedLocked() map[string]bool {
	switch {
	case appliedPaused != nil:
		return appliedPaused
	case formerPaused != nil:
		return formerPaused
	}
	return pausedLocked()
}

// nothingDownloadedLocked reports whether lists should be in force but none of
// them was ever downloaded. mergeMu must be held.
func nothingDownloadedLocked() bool {
	paused := pausedLocked()
	missing := false
	for _, list := range cfgBlocklists {
		if !inForce(paused, list) {
			continue
		}
		if !missingLists[list.Name] {
			return false
		}
		missing = true
	}
	return missing
}

// targetMatchesLocked reports whether the target file has the lists the state
// asks for. mergeMu must be held.
func targetMatchesLocked() bool {
	if appliedPaused == nil {
		return false
	}

	paused := pausedLocked()
	return !slices.ContainsFunc(cfgBlocklists, func(list listConfig) bool {
		return inForce(paused, list) != inForce(appliedPaused, list)
	})
}

func setSwitchMetrics(paused map[string]bool) {
	metricBlockingEnabled.Set(boolToFloat(!paused[switchBlocking]))
	for _, list := range cfgBlocklists {
		metricListEnabled.WithLabelValues(list.Name).Set(boolToFloat(inForce(paused, list) && !missingLists[list.Name]))
	}
}

// setAppliedLocked records that the target file is right for paused. mergeMu must be held.
func setAppliedLocked(paused map[string]bool) {
	appliedPaused = paused
	setSwitchMetrics(paused)
}

// syncTargetLocked brings the target file in line with the state, writing it
// only if the lists in force changed. mergeMu must be held.
func syncTargetLocked() error {
	if targetMatchesLocked() {
		setAppliedLocked(pausedLocked())
		return nil
	}

	return mergeLocked()
}

func blockingEnabled() bool {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	return !blockState[switchBlocking].Paused
}

// setBlocking enables or disables blocking, without an end. If the target file
// cannot be written, the next reload writes it.
func setBlocking(enabled bool) error {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	blockState[switchBlocking] = switchState{Paused: !enabled}
	slog.Info("blocking changed", "enabled", enabled)

	return mergeLocked()
}

// changeSwitchLocked applies next to a switch: updates the target file and
// saves the state. If either fails the former state stays in force. mergeMu must
// be held.
func changeSwitchLocked(name string, next switchState) error {
	prev := blockState[name]
	blockState[name] = next

	err := syncTargetLocked()
	if err == nil {
		err = saveState()
	}
	if err != nil {
		blockState[name] = prev
		if syncErr := syncTargetLocked(); syncErr != nil {
			slog.Error("failed to restore the target file", "err", syncErr.Error())
		}
		return err
	}

	attrs := []any{"switch", name, "on", !next.Paused}
	if !next.Until.IsZero() {
		attrs = append(attrs, "until", next.Until)
	}
	slog.Info("switch changed", attrs...)

	return nil
}

// endPausesLocked ends the pauses whose time has come, and reports whether any
// did. The target file is left to the caller. mergeMu must be held.
func endPausesLocked() bool {
	ended := false
	for name, state := range blockState {
		if !state.Paused || state.Until.IsZero() || now().Before(state.Until) {
			continue
		}

		state.Paused = false
		state.Until = time.Time{}
		state.For = 0
		blockState[name] = state
		ended = true
		slog.Info("pause ended", "switch", name)
	}

	// if this fails the saved ends are in the past, which still means on
	if ended {
		if err := saveState(); err != nil {
			slog.Error("failed to save state", "err", err.Error())
		}
	}

	return ended
}

// tickLocked ends the pauses when it is time, and writes the target file again
// if it does not match the state. mergeMu must be held.
func tickLocked() {
	ended := endPausesLocked()
	if !ended && (targetMatchesLocked() || now().Before(retryAt)) {
		return
	}

	if err := syncTargetLocked(); err != nil {
		retryAt = now().Add(retryInterval)
		slog.Error("failed to merge lists", "err", err.Error())
	}
}

// loadState restores the state from the state file, if one is configured, and
// sets the switch metrics. Anything wrong with the file means blocking with all
// lists.
func loadState() {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	if cfgStateFile != "" {
		readStateLocked()
	}
	setSwitchMetrics(filePausedLocked())
}

func readStateLocked() {
	b, err := os.ReadFile(cfgStateFile)
	if errors.Is(err, os.ErrNotExist) {
		return
	}

	var saved map[string]switchState
	if err == nil {
		err = json.Unmarshal(b, &saved)
	}
	if err != nil {
		slog.Error("cannot load state, blocking", "path", cfgStateFile, "err", err.Error())
		return
	}

	// lists no longer configured are dropped
	for _, name := range switchNames() {
		if state, ok := saved[name]; ok {
			blockState[name] = state
		}
	}
	// before any pause ends: the target file is still as the former run left it
	formerPaused = pausedLocked()

	if limitPausesLocked() {
		if err := saveState(); err != nil {
			slog.Error("failed to save state", "err", err.Error())
		}
	}
	endPausesLocked()
}

// limitPausesLocked keeps the time left of the loaded pauses within their length,
// as the clock may be wrong, and reports whether any was cut. mergeMu must be held.
func limitPausesLocked() bool {
	limited := false
	for name, state := range blockState {
		if !state.Paused || state.Until.IsZero() {
			continue
		}

		length := time.Duration(min(state.For, int64(maxPause/time.Second))) * time.Second
		current := now()
		left := state.Until.Sub(current)
		if left > length {
			left = length
			limited = true
		}
		// from now() so that the pause follows the monotonic clock
		state.Until = current.Add(left)
		blockState[name] = state
	}
	return limited
}

// saveState atomically writes the state file.
func saveState() error {
	b, err := json.Marshal(blockState)
	if err != nil {
		return err
	}

	tmpPath := cfgStateFile + ".tmp"
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}

	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	_, err = tmp.Write(b)
	if err != nil {
		return err
	}

	err = tmp.Sync()
	if err != nil {
		return err
	}

	err = tmp.Close()
	if err != nil {
		return err
	}

	err = os.Rename(tmpPath, cfgStateFile)
	if err != nil {
		return err
	}

	// the new state is in place, so this is not a failure to save it
	if err := syncDir(filepath.Dir(cfgStateFile)); err != nil {
		slog.Error("failed to sync the state directory", "err", err.Error())
	}

	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	return dir.Sync()
}
