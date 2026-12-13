package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Drivetek Connect 1.5 dropped the Pangolin name from everything it saves
// (NAMING.md in the drivetek-connect umbrella repository). Earlier versions'
// files are moved to the new names once, on the first start of 1.5: the
// privileged process (Linux daemon, Windows manager service) moves the
// system-wide ones and the UI moves the user's own. Each step does nothing
// when there is nothing left to move, so running it again is harmless.
//
// The old names below are only read here, to move what earlier versions
// saved.
const (
	legacyConfigFileName = "pangolin.json"
	legacyLogFileBase    = "pangolin"
)

// LogFileBase names the log files: LogFileBase.log, and
// LogFileBase-YYYY-MM-DD.log once rotated.
const LogFileBase = "drivetek-connect"

// LogFileName is the current log file's name.
const LogFileName = LogFileBase + ".log"

// MigrationNotes records what a migration did, or failed to do, so it can be
// logged once logging is set up (the log files may be among what moves).
type MigrationNotes []string

func (n *MigrationNotes) addf(format string, args ...any) {
	*n = append(*n, fmt.Sprintf(format, args...))
}

// moveLegacyDir moves everything in oldDir to newDir and removes oldDir.
// newDir is created if needed; an entry that newDir already has wins over
// oldDir's, which is deleted. skip names entries to delete rather than move.
// A missing oldDir is nothing to do.
func moveLegacyDir(oldDir, newDir string, skip map[string]bool, notes *MigrationNotes) {
	fi, err := os.Lstat(oldDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			notes.addf("failed to read %s: %v", oldDir, err)
		}
		return
	}
	if !fi.IsDir() {
		notes.addf("left %s alone: it is not a directory", oldDir)
		return
	}
	if _, err := os.Lstat(newDir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
			notes.addf("failed to create %s: %v", filepath.Dir(newDir), err)
			return
		}
		if len(skip) == 0 {
			if err := os.Rename(oldDir, newDir); err == nil {
				notes.addf("moved %s to %s", oldDir, newDir)
				return
			}
		}
		if err := os.Mkdir(newDir, fi.Mode().Perm()); err != nil {
			notes.addf("failed to create %s: %v", newDir, err)
			return
		}
	}
	moved, kept, err := mergeDir(oldDir, newDir, skip)
	if err != nil {
		notes.addf("moved %d entries from %s to %s, then stopped: %v", moved, oldDir, newDir, err)
		return // keep oldDir and what is left in it for the next start
	}
	if err := os.RemoveAll(oldDir); err != nil {
		notes.addf("moved %d entries from %s to %s but failed to remove it: %v", moved, oldDir, newDir, err)
		return
	}
	switch {
	case kept > 0:
		notes.addf("moved %d entries from %s to %s; %d it already had were kept and the old copies deleted", moved, oldDir, newDir, kept)
	case moved == 0:
		notes.addf("removed %s, which had nothing left to move", oldDir)
	default:
		notes.addf("moved %d entries from %s to %s", moved, oldDir, newDir)
	}
}

// mergeDir moves oldDir's entries into the existing directory newDir,
// merging subdirectories both have. It counts the entries moved and those
// left behind because newDir has them already.
func mergeDir(oldDir, newDir string, skip map[string]bool) (moved, kept int, err error) {
	entries, err := os.ReadDir(oldDir)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if skip[e.Name()] {
			continue
		}
		from := filepath.Join(oldDir, e.Name())
		to := filepath.Join(newDir, e.Name())
		fi, statErr := os.Lstat(to)
		switch {
		case statErr == nil && fi.IsDir() && e.IsDir():
			m, k, err := mergeDir(from, to, nil)
			moved, kept = moved+m, kept+k
			if err != nil {
				return moved, kept, err
			}
		case statErr == nil:
			kept++
		default:
			if err := os.Rename(from, to); err != nil {
				return moved, kept, err
			}
			moved++
		}
	}
	return moved, kept, nil
}

// moveLegacyEntries moves the named entries of oldDir to newDir, under the
// new name each maps to, and removes oldDir if that leaves it empty. Other
// entries stay: the folder may hold files that aren't this app's. A file
// newDir already has wins over oldDir's, which is deleted; folders both have
// are merged the same way.
func moveLegacyEntries(oldDir, newDir string, names map[string]string, notes *MigrationNotes) {
	if fi, err := os.Lstat(oldDir); err != nil || !fi.IsDir() {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			notes.addf("failed to read %s: %v", oldDir, err)
		}
		return
	}
	for oldName, newName := range names {
		from := filepath.Join(oldDir, oldName)
		if _, err := os.Lstat(from); err != nil {
			continue
		}
		to := filepath.Join(newDir, newName)
		if fi, err := os.Lstat(to); err == nil {
			if fromInfo, err := os.Lstat(from); err == nil && fromInfo.IsDir() && fi.IsDir() {
				// Both have the folder (logs): merge, keeping newDir's files.
				if _, _, err := mergeDir(from, to, nil); err != nil {
					notes.addf("failed to merge %s into %s: %v", from, to, err)
					continue
				}
			}
			if err := os.RemoveAll(from); err != nil {
				notes.addf("failed to remove %s (%s replaces it): %v", from, to, err)
			} else {
				notes.addf("removed %s: %s replaces it", from, to)
			}
			continue
		}
		if err := os.MkdirAll(newDir, 0o755); err != nil {
			notes.addf("failed to create %s: %v", newDir, err)
			return
		}
		if err := os.Rename(from, to); err != nil {
			notes.addf("failed to move %s to %s: %v", from, to, err)
			continue
		}
		notes.addf("moved %s to %s", from, to)
	}
	_ = os.Remove(oldDir) // only if nothing else is left in it
}

// renameLegacyFile renames dir/oldName to dir/newName. When newName already
// exists it wins and oldName is deleted.
func renameLegacyFile(dir, oldName, newName string, notes *MigrationNotes) {
	from := filepath.Join(dir, oldName)
	to := filepath.Join(dir, newName)
	if _, err := os.Lstat(from); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			notes.addf("failed to read %s: %v", from, err)
		}
		return
	}
	if _, err := os.Lstat(to); err == nil {
		if err := os.Remove(from); err != nil {
			notes.addf("failed to remove %s (%s replaces it): %v", from, newName, err)
			return
		}
		notes.addf("removed %s: %s replaces it", from, newName)
		return
	}
	if err := os.Rename(from, to); err != nil {
		notes.addf("failed to rename %s to %s: %v", from, newName, err)
		return
	}
	notes.addf("renamed %s to %s", from, newName)
}

// migrateLogFiles renames the log and its rotated copies in dir from the
// old base name to LogFileBase. A current log that can't take the new name
// (the new one exists already) keeps its date as a rotated copy.
func migrateLogFiles(dir string, notes *MigrationNotes) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			notes.addf("failed to read %s: %v", dir, err)
		}
		return
	}
	oldCurrent := legacyLogFileBase + ".log"
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, legacyLogFileBase) || !strings.HasSuffix(name, ".log") {
			continue
		}
		switch {
		case name == oldCurrent:
			if _, err := os.Lstat(filepath.Join(dir, LogFileName)); err == nil {
				// Both exist: keep the old one as the rotated copy of its day.
				info, err := e.Info()
				if err != nil {
					continue
				}
				renameLegacyFile(dir, name, LogFileBase+"-"+info.ModTime().Format("2006-01-02")+".log", notes)
				continue
			}
			renameLegacyFile(dir, name, LogFileName, notes)
		case strings.HasPrefix(name, legacyLogFileBase+"-"):
			renameLegacyFile(dir, name, LogFileBase+strings.TrimPrefix(name, legacyLogFileBase), notes)
		}
	}
}

// configFileIn returns the config file in dir, or the old-named one when
// only that exists yet (another process moves it, or will).
func configFileIn(dir string) string {
	path := filepath.Join(dir, ConfigFileName)
	if _, err := os.Lstat(path); err == nil {
		return path
	}
	legacy := filepath.Join(dir, legacyConfigFileName)
	if _, err := os.Lstat(legacy); err == nil {
		return legacy
	}
	return path
}
