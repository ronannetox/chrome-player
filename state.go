package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

func getConfigDir() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	dir := filepath.Join(base, "chrome-player")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

func resetChromeWindowPlacement(profileDir string) {
	prefsPath := filepath.Join(profileDir, "Default", "Preferences")
	raw, err := os.ReadFile(prefsPath)
	if err != nil {
		return
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return
	}
	browser, ok := data["browser"].(map[string]any)
	if !ok {
		return
	}
	removed := false
	for k := range browser {
		if strings.HasPrefix(k, "window_placement") {
			delete(browser, k)
			removed = true
		}
	}
	if !removed {
		return
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", prefsPath, os.Getpid())
	if os.WriteFile(tmpPath, encoded, 0o600) == nil {
		_ = os.Rename(tmpPath, prefsPath)
	}
}

func acquireChromeProfile(configDir, fallbackProfileDir string) (string, *os.File) {
	persistent := filepath.Join(configDir, "chrome-profile")
	_ = os.MkdirAll(persistent, 0o755)
	lockPath := filepath.Join(configDir, "profile.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return persistent, f
		}
		_ = f.Close()
	}
	srcPrefs := filepath.Join(persistent, "Default", "Preferences")
	if raw, err := os.ReadFile(srcPrefs); err == nil {
		dstDefault := filepath.Join(fallbackProfileDir, "Default")
		_ = os.MkdirAll(dstDefault, 0o755)
		_ = os.WriteFile(filepath.Join(dstDefault, "Preferences"), raw, 0o600)
	}
	return fallbackProfileDir, nil
}

type GlobalPrefs struct {
	Volume        *float64 `json:"volume,omitempty"`
	Muted         *bool    `json:"muted,omitempty"`
	LastDir       string   `json:"lastDir,omitempty"`
	VaapiChecked  bool     `json:"vaapiChecked,omitempty"`
	VaapiDevice   string   `json:"vaapiDevice,omitempty"`
	VaapiLowPower bool     `json:"vaapiLowPower,omitempty"`
}

type FileEntry struct {
	Position  float64 `json:"position"`
	Duration  float64 `json:"duration,omitempty"`
	AudioIdx  *int    `json:"audioIdx,omitempty"`
	SubKey    string  `json:"subKey,omitempty"`
	UpdatedAt int64   `json:"updatedAt"`
}

type PersistedState struct {
	Global GlobalPrefs          `json:"global"`
	Files  map[string]FileEntry `json:"files"`
}

type StateUpdatePayload struct {
	Position *float64 `json:"position"`
	Duration *float64 `json:"duration"`
	Volume   *float64 `json:"volume"`
	Muted    *bool    `json:"muted"`
	AudioIdx *int     `json:"audioIdx"`
	SubKey   string   `json:"subKey"`
	Ended    bool     `json:"ended"`
}

type StateStore struct {
	configDir string
	statePath string
	lockPath  string
	mu        sync.Mutex
}

func NewStateStore(configDir string) *StateStore {
	return &StateStore{
		configDir: configDir,
		statePath: filepath.Join(configDir, "state.json"),
		lockPath:  filepath.Join(configDir, "state.lock"),
	}
}

func (s *StateStore) readUnlocked() PersistedState {
	ps := PersistedState{Files: make(map[string]FileEntry)}
	raw, err := os.ReadFile(s.statePath)
	if err != nil {
		return ps
	}
	_ = json.Unmarshal(raw, &ps)
	if ps.Files == nil {
		ps.Files = make(map[string]FileEntry)
	}
	return ps
}

func (s *StateStore) writeUnlocked(ps PersistedState) {
	encoded, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", s.statePath, os.Getpid())
	if os.WriteFile(tmpPath, encoded, 0o600) == nil {
		_ = os.Rename(tmpPath, s.statePath)
	}
}

func (s *StateStore) withFileLock(exclusive bool, fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.MkdirAll(s.configDir, 0o755)
	lf, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fn()
		return
	}
	defer lf.Close()
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	_ = syscall.Flock(int(lf.Fd()), how)
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	fn()
}

func (s *StateStore) Load() PersistedState {
	var ps PersistedState
	s.withFileLock(false, func() {
		ps = s.readUnlocked()
	})
	return ps
}

func (s *StateStore) GetLastDir() string {
	ps := s.Load()
	if ps.Global.LastDir != "" {
		if fi, err := os.Stat(ps.Global.LastDir); err == nil && fi.IsDir() {
			return ps.Global.LastDir
		}
	}
	return ""
}

func (s *StateStore) SaveLastDir(dir string) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	s.withFileLock(true, func() {
		ps := s.readUnlocked()
		ps.Global.LastDir = dir
		s.writeUnlocked(ps)
	})
}

func (s *StateStore) SaveVaapiCache(device string, lowPower bool) {
	s.withFileLock(true, func() {
		ps := s.readUnlocked()
		ps.Global.VaapiChecked = true
		ps.Global.VaapiDevice = device
		ps.Global.VaapiLowPower = lowPower
		s.writeUnlocked(ps)
	})
}

func isNearEnd(pos, dur float64) bool {
	if dur <= 0 {
		return false
	}
	if dur >= 60 && pos >= dur-10 {
		return true
	}
	if dur < 60 && pos >= dur-2 {
		return true
	}
	return pos/dur >= 0.985
}

func (s *StateStore) UpdatePlayback(fileKey string, p StateUpdatePayload) {
	s.withFileLock(true, func() {
		ps := s.readUnlocked()
		if p.Volume != nil {
			v := *p.Volume
			if v < 0 {
				v = 0
			} else if v > 1 {
				v = 1
			}
			v = float64(int(v*1000+0.5)) / 1000
			ps.Global.Volume = &v
		}
		if p.Muted != nil {
			m := *p.Muted
			ps.Global.Muted = &m
		}

		entry := ps.Files[fileKey]
		if p.Duration != nil && *p.Duration > 0 {
			entry.Duration = float64(int(*p.Duration*1000+0.5)) / 1000
		}
		if p.Ended {
			entry.Position = 0
		} else if p.Position != nil && *p.Position >= 0 {
			pos := *p.Position
			if isNearEnd(pos, entry.Duration) {
				entry.Position = 0
			} else {
				entry.Position = float64(int(pos*1000+0.5)) / 1000
			}
		}
		if p.AudioIdx != nil {
			a := *p.AudioIdx
			entry.AudioIdx = &a
		}
		if p.SubKey != "" {
			entry.SubKey = p.SubKey
		}
		entry.UpdatedAt = time.Now().Unix()
		ps.Files[fileKey] = entry

		if len(ps.Files) > maxSavedFiles {
			type kv struct {
				k string
				v FileEntry
			}
			list := make([]kv, 0, len(ps.Files))
			for k, v := range ps.Files {
				list = append(list, kv{k, v})
			}
			sort.Slice(list, func(i, j int) bool { return list[i].v.UpdatedAt > list[j].v.UpdatedAt })
			trimmed := make(map[string]FileEntry, maxSavedFiles)
			for _, item := range list[:maxSavedFiles] {
				trimmed[item.k] = item.v
			}
			ps.Files = trimmed
		}
		s.writeUnlocked(ps)
	})
}
