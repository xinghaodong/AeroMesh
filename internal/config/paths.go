// 文件说明：全局目录架构与配置文件（config.json）读写、校验模块。
// 核心职责：
// 1. 强制隔离 AppDir（程序）、ConfigDir（配置）、EnginesDir（引擎）与 WorkDir（data/tmp 数据工作区）；
// 2. 自动挑选容量充足的非系统盘作为默认存储根目录，并防止用户把工作区和引擎目录互相嵌套或设为磁盘根目录；
// 3. 定义并发队列数（ParallelQueue）和单任务线程数（MaxConcurrency）等持久化配置结构。

package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths enforces strict separation of AppDir, ConfigDir, EnginesDir, and WorkDir (data + tmp).
type Paths struct {
	AppDir     string `json:"appDir"`
	ConfigDir  string `json:"configDir"`
	EnginesDir string `json:"enginesDir"`
	WorkDir    string `json:"workDir"`
	DataDir    string `json:"dataDir"`
	TmpDir     string `json:"tmpDir"`
	Platform   string `json:"platform"`
	Arch       string `json:"arch"`
}

// AppConfig is persisted in ConfigDir/config.json.
// ParallelQueue == 0 and MaxConcurrency == 0 enable automatic hardware-based allocation.
type AppConfig struct {
	EnginesDir           string `json:"enginesDir"`
	WorkDir              string `json:"workDir"`
	ActiveEngine         string `json:"activeEngine,omitempty"`
	MaxConcurrency       int    `json:"maxConcurrency"`
	Ktx2Threads          int    `json:"ktx2Threads"`
	ParallelQueue        int    `json:"parallelQueue"`
	PreventSleep         bool   `json:"preventSleep"`
	DeleteOutputOnRemove bool   `json:"deleteOutputOnRemove,omitempty"`
}

// ResolveDefaultPaths computes initial separated directories, preferring non-system fixed drives for heavy storage.
func ResolveDefaultPaths() Paths {
	appDir := "."
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		appDir = filepath.Dir(exePath)
	}

	cfgRoot, err := os.UserConfigDir()
	if err != nil || cfgRoot == "" {
		cfgRoot = appDir
	}
	configDir := filepath.Join(cfgRoot, "AeroMesh")

	dataRoot := pickDefaultDataRoot()
	enginesDir := filepath.Join(dataRoot, "engines")
	workDir := filepath.Join(dataRoot, "workspace")

	return BuildPaths(appDir, configDir, enginesDir, workDir)
}

// BuildPaths normalizes separated directory paths while keeping DataDir and TmpDir paired under WorkDir.
func BuildPaths(appDir, configDir, enginesDir, workDir string) Paths {
	workClean := filepath.Clean(workDir)
	return Paths{
		AppDir:     filepath.Clean(appDir),
		ConfigDir:  filepath.Clean(configDir),
		EnginesDir: filepath.Clean(enginesDir),
		WorkDir:    workClean,
		DataDir:    filepath.Join(workClean, "data"),
		TmpDir:     filepath.Join(workClean, "tmp"),
		Platform:   runtime.GOOS,
		Arch:       runtime.GOARCH,
	}
}

// DefaultConfig returns sensible initial preferences using automatic CPU/RAM resource planning.
func DefaultConfig() AppConfig {
	p := ResolveDefaultPaths()
	return AppConfig{
		EnginesDir:     p.EnginesDir,
		WorkDir:        p.WorkDir,
		MaxConcurrency: 0,
		Ktx2Threads:    0,
		ParallelQueue:  0,
		PreventSleep:   true,
	}
}

// ValidateSeparatedDirs validates that enginesDir and workDir are non-root absolute paths that do not overlap.
func ValidateSeparatedDirs(enginesDir, workDir string) (string, string, error) {
	e := strings.TrimSpace(enginesDir)
	w := strings.TrimSpace(workDir)
	if e == "" || w == "" {
		return "", "", errors.New("引擎目录与工作区目录不能为空")
	}
	eClean := filepath.Clean(e)
	wClean := filepath.Clean(w)

	if !filepath.IsAbs(eClean) || !filepath.IsAbs(wClean) {
		return "", "", errors.New("请填写完整的绝对目录路径（不能使用相对路径）")
	}
	if isDriveRoot(eClean) || isDriveRoot(wClean) {
		return "", "", errors.New("不能直接使用磁盘根目录（请指定子文件夹，例如 D:\\AeroMesh\\workspace）")
	}
	if sameOrNested(eClean, wClean) {
		return "", "", errors.New("引擎目录与工作区目录必须彻底隔离，不能相同或互相包含")
	}
	return eClean, wClean, nil
}

func isDriveRoot(p string) bool {
	parent := filepath.Dir(p)
	return parent == p
}

func sameOrNested(a, b string) bool {
	if runtime.GOOS == "windows" {
		a = strings.ToLower(a)
		b = strings.ToLower(b)
	}
	if a == b {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

// Store manages loading and atomic persistence of config.json inside ConfigDir.
type Store struct {
	configFile string
	appDir     string
	configDir  string
}

// NewStore creates a config Store rooted at the resolved ConfigDir.
func NewStore() *Store {
	def := ResolveDefaultPaths()
	return NewStoreAt(def.AppDir, def.ConfigDir)
}

// NewStoreAt creates a config Store at explicit directories (primarily for testing).
func NewStoreAt(appDir, configDir string) *Store {
	return &Store{
		configFile: filepath.Join(configDir, "config.json"),
		appDir:     filepath.Clean(appDir),
		configDir:  filepath.Clean(configDir),
	}
}

// LoadOrInit reads config.json if present, or writes and returns DefaultConfig.
func (s *Store) LoadOrInit() (AppConfig, Paths, error) {
	cfg := DefaultConfig()
	raw, err := os.ReadFile(s.configFile)
	if err == nil {
		type rawCfg struct {
			EnginesDir           string `json:"enginesDir"`
			WorkDir              string `json:"workDir"`
			ActiveEngine         string `json:"activeEngine"`
			MaxConcurrency       *int   `json:"maxConcurrency"`
			Ktx2Threads          *int   `json:"ktx2Threads"`
			ParallelQueue        *int   `json:"parallelQueue"`
			PreventSleep         *bool  `json:"preventSleep"`
			DeleteOutputOnRemove *bool  `json:"deleteOutputOnRemove"`
		}
		var loaded rawCfg
		if uerr := json.Unmarshal(raw, &loaded); uerr == nil {
			if e, w, verr := ValidateSeparatedDirs(loaded.EnginesDir, loaded.WorkDir); verr == nil {
				cfg.EnginesDir = e
				cfg.WorkDir = w
			}
			if strings.TrimSpace(loaded.ActiveEngine) != "" {
				cfg.ActiveEngine = strings.TrimSpace(loaded.ActiveEngine)
			}
			if loaded.MaxConcurrency != nil && *loaded.MaxConcurrency >= 0 && *loaded.MaxConcurrency <= 64 {
				cfg.MaxConcurrency = *loaded.MaxConcurrency
			}
			if loaded.Ktx2Threads != nil && *loaded.Ktx2Threads >= 0 && *loaded.Ktx2Threads <= 32 {
				cfg.Ktx2Threads = *loaded.Ktx2Threads
			}
			if loaded.ParallelQueue != nil && *loaded.ParallelQueue >= 0 && *loaded.ParallelQueue <= 4 {
				cfg.ParallelQueue = *loaded.ParallelQueue
			}
			if loaded.PreventSleep != nil {
				cfg.PreventSleep = *loaded.PreventSleep
			}
			if loaded.DeleteOutputOnRemove != nil {
				cfg.DeleteOutputOnRemove = *loaded.DeleteOutputOnRemove
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, Paths{}, err
	} else {
		if serr := s.Save(cfg); serr != nil {
			return cfg, Paths{}, serr
		}
	}

	paths := BuildPaths(s.appDir, s.configDir, cfg.EnginesDir, cfg.WorkDir)
	return cfg, paths, nil
}

// Save writes AppConfig atomically via a temporary file and rename.
func (s *Store) Save(cfg AppConfig) error {
	eClean, wClean, err := ValidateSeparatedDirs(cfg.EnginesDir, cfg.WorkDir)
	if err != nil {
		return err
	}
	cfg.EnginesDir = eClean
	cfg.WorkDir = wClean

	if cfg.ParallelQueue < 0 {
		cfg.ParallelQueue = 0
	} else if cfg.ParallelQueue > 4 {
		cfg.ParallelQueue = 4
	}
	if cfg.MaxConcurrency < 0 {
		cfg.MaxConcurrency = 0
	} else if cfg.MaxConcurrency > 64 {
		cfg.MaxConcurrency = 64
	}
	if err := os.MkdirAll(s.configDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.configFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.configFile)
}

// EnsureWorkspaceDirs ensures EnginesDir, DataDir, and TmpDir exist on disk.
func EnsureWorkspaceDirs(p Paths) error {
	for _, dir := range []string{p.ConfigDir, p.EnginesDir, p.WorkDir, p.DataDir, p.TmpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}
