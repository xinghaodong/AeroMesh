// 文件说明：config 包的单元测试文件（Go 约定以 _test.go 结尾，执行 go test 时自动运行）。
// 核心职责：验证配置文件首次初始化、合法路径保存、嵌套/根目录非法拦截，以及算力自动调度策略。

package config

import (
	"path/filepath"
	"testing"
)

func TestStoreLoadSaveAndValidation(t *testing.T) {
	tmp := t.TempDir()
	appDir := filepath.Join(tmp, "app")
	cfgDir := filepath.Join(tmp, "cfg")
	store := NewStoreAt(appDir, cfgDir)

	cfg, paths, err := store.LoadOrInit()
	if err != nil {
		t.Fatalf("LoadOrInit failed: %v", err)
	}
	if cfg.MaxConcurrency != 0 || cfg.ParallelQueue != 0 || cfg.DeleteOutputOnRemove {
		t.Fatalf("expected auto defaults (0) and DeleteOutputOnRemove=false, got %+v", cfg)
	}
	if paths.DataDir != filepath.Join(cfg.WorkDir, "data") {
		t.Fatalf("expected DataDir under WorkDir, got %s", paths.DataDir)
	}
	if paths.TmpDir != filepath.Join(cfg.WorkDir, "tmp") {
		t.Fatalf("expected TmpDir under WorkDir, got %s", paths.TmpDir)
	}

	customEngines := filepath.Join(tmp, "engines")
	customWork := filepath.Join(tmp, "work")
	cfg.EnginesDir = customEngines
	cfg.WorkDir = customWork
	cfg.MaxConcurrency = 8
	cfg.ParallelQueue = 2
	cfg.DeleteOutputOnRemove = true

	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, reloadedPaths, err := store.LoadOrInit()
	if err != nil {
		t.Fatalf("second LoadOrInit failed: %v", err)
	}
	if loaded.EnginesDir != customEngines || loaded.WorkDir != customWork || loaded.MaxConcurrency != 8 || loaded.ParallelQueue != 2 || !loaded.DeleteOutputOnRemove {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	if reloadedPaths.DataDir != filepath.Join(customWork, "data") {
		t.Fatalf("unexpected reloaded DataDir: %s", reloadedPaths.DataDir)
	}

	cfg.EnginesDir = customWork
	if err := store.Save(cfg); err == nil {
		t.Fatalf("expected error when enginesDir == workDir")
	}
	cfg.EnginesDir = filepath.Join(customWork, "nested")
	if err := store.Save(cfg); err == nil {
		t.Fatalf("expected error when enginesDir is nested inside workDir")
	}
	cfg.EnginesDir = "relative/path"
	if err := store.Save(cfg); err == nil {
		t.Fatalf("expected error for relative path")
	}
}

func TestResolveResourcePlan(t *testing.T) {
	// 1. Laptop (18 threads, 32 GB) in full auto -> queue 1, 16 threads, ktx2 1 (per-texture; outer tiling already parallelizes across cores)
	laptop := ResolveResourcePlan(AppConfig{}, HardwareProfile{CPUCores: 18, TotalRAMGB: 32})
	if laptop.EffectiveParallelQueue != 1 || laptop.EffectiveMaxConcurrency != 16 || laptop.EffectiveKtx2Threads != 1 {
		t.Fatalf("unexpected laptop plan: %+v", laptop)
	}
	if laptop.MaxAllowedQueue != 2 || laptop.MaxAllowedThreads != 18 {
		t.Fatalf("unexpected laptop caps: %+v", laptop)
	}

	// 2. Laptop (18 threads, 32 GB) with manual bad inputs (queue=4, threads=64) -> clamped cleanly!
	clamped := ResolveResourcePlan(AppConfig{ParallelQueue: 4, MaxConcurrency: 64}, HardwareProfile{CPUCores: 18, TotalRAMGB: 32})
	if clamped.EffectiveParallelQueue != 2 || clamped.EffectiveMaxConcurrency != 18 || clamped.Warning == "" {
		t.Fatalf("expected hardware clamping + warning on laptop, got %+v", clamped)
	}

	// 3. Super workstation (128 threads, 512 GB) in full auto -> queue 3, capped at 24 threads & ktx2 1
	server := ResolveResourcePlan(AppConfig{}, HardwareProfile{CPUCores: 128, TotalRAMGB: 512})
	if server.EffectiveParallelQueue != 3 || server.EffectiveMaxConcurrency != 24 || server.EffectiveKtx2Threads != 1 {
		t.Fatalf("unexpected server plan: %+v", server)
	}

	// 4. Explicit Ktx2Threads override is preserved even when auto threads is enabled
	override := ResolveResourcePlan(AppConfig{Ktx2Threads: 8}, HardwareProfile{CPUCores: 18, TotalRAMGB: 32})
	if override.EffectiveKtx2Threads != 8 {
		t.Fatalf("expected explicit Ktx2Threads=8 to be preserved, got %+v", override)
	}

	// 5. DetectHardware sanity check
	hw := DetectHardware()
	if hw.CPUCores < 1 {
		t.Fatalf("invalid CPUCores: %+v", hw)
	}
}
