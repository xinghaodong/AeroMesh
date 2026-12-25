// 文件说明：高斯扩展包清单解析、SHA-256 校验、单版本原子替换与删除单元测试。
package updater

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSplatManifest(t *testing.T) {
	raw := []byte(`{
		"schemaVersion": 1,
		"version": "1.0.0-brush.f0c682c-gotiler.3.2.0",
		"platform": "windows",
		"arch": "amd64",
		"size": 123456,
		"sha256": "ABCDEF",
		"urls": ["https://example.com/splat.zip"]
	}`)
	m, err := ParseSplatManifest(raw)
	if err != nil {
		t.Fatalf("ParseSplatManifest failed: %v", err)
	}
	if m.SHA256 != "abcdef" || m.Version != "1.0.0-brush.f0c682c-gotiler.3.2.0" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if _, err := ParseSplatManifest([]byte(`{"version":"1.0.0"}`)); err == nil {
		t.Fatal("expected error when urls missing")
	}
}

func TestInstallReplaceAndRemoveSplatPack(t *testing.T) {
	tmp := t.TempDir()
	splatDir := filepath.Join(tmp, "splat")

	makeZip := func(name string, files map[string]string) string {
		zp := filepath.Join(tmp, name)
		f, err := os.Create(zp)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for k, v := range files {
			w, err := zw.Create(k)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(v)); err != nil {
				t.Fatal(err)
			}
		}
		_ = zw.Close()
		_ = f.Close()
		return zp
	}

	// 1. 缺 gotiler.exe 应报错且不留下 current
	badZip := makeZip("bad.zip", map[string]string{"brush.exe": "b"})
	if _, err := InstallSplatPackFromZip(context.Background(), badZip, splatDir, "bad", "", nil); err == nil {
		t.Fatal("expected error for incomplete splat pack")
	}
	if _, ok := ReadInstalledSplatPack(splatDir); ok {
		t.Fatal("should not report installed pack after failure")
	}

	// 2. 安装 v1
	zip1 := makeZip("v1.zip", map[string]string{
		"brush.exe":       "brush-v1",
		"gotiler.exe":     "gotiler-v1",
		"share/proj.ini":  "proj",
	})
	sha1, err := VerifySHA256(zip1, "")
	if err != nil {
		t.Fatal(err)
	}
	info1, err := InstallSplatPackFromZip(context.Background(), zip1, splatDir, "1.0.0", sha1, nil)
	if err != nil {
		t.Fatalf("install v1 failed: %v", err)
	}
	if info1.Version != "1.0.0" || info1.SHA256 != sha1 {
		t.Fatalf("unexpected info1: %+v", info1)
	}

	// 3. 单版本覆盖安装 v2
	zip2 := makeZip("v2.zip", map[string]string{
		"brush.exe":   "brush-v2",
		"gotiler.exe": "gotiler-v2",
	})
	info2, err := InstallSplatPackFromZip(context.Background(), zip2, splatDir, "2.0.0", "", nil)
	if err != nil {
		t.Fatalf("install v2 failed: %v", err)
	}
	if info2.Version != "2.0.0" {
		t.Fatalf("expected version 2.0.0, got %s", info2.Version)
	}
	readBack, ok := ReadInstalledSplatPack(splatDir)
	if !ok || readBack.Version != "2.0.0" {
		t.Fatalf("unexpected readBack: ok=%v info=%+v", ok, readBack)
	}

	// 4. 清理
	if err := RemoveInstalledSplatPack(splatDir); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if _, ok := ReadInstalledSplatPack(splatDir); ok {
		t.Fatal("expected pack removed")
	}
}
