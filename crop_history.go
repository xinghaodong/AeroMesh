// 文件说明：真裁剪副本命名规则、历史目录扫描、默认版本合法性校验与重复导出 SHA-256 检测。

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func suggestUniqueCropOutName(taskDir string) string {
	parent := filepath.Dir(taskDir)
	base := filepath.Base(taskDir) + "-cropped"
	if _, err := os.Stat(filepath.Join(parent, base)); errors.Is(err, os.ErrNotExist) {
		return base
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if _, err := os.Stat(filepath.Join(parent, candidate)); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix())
}

func sanitizeCropOutName(raw string, taskDir string) (string, error) {
	defaultName := suggestUniqueCropOutName(taskDir)
	name := strings.TrimSpace(raw)
	if name == "" {
		name = defaultName
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || name == "." || name == ".." {
		return "", errors.New("导出目录名称包含非法字符，请使用纯文件夹名")
	}
	if strings.EqualFold(name, filepath.Base(taskDir)) {
		return "", errors.New("导出目录不能与原任务目录同名（禁止覆盖原成果）")
	}
	return name, nil
}

func fileSHA256Trimmed(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(bytes.TrimSpace(raw))
	return hex.EncodeToString(sum[:])
}

func detectExportedCropKeys(cropDir string) []string {
	var keys []string
	if isRegularFile(filepath.Join(cropDir, "splat_tiles", "tileset.json")) {
		keys = append(keys, "splat")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_orthophoto", "odm_orthophoto.tif")) {
		keys = append(keys, "dom")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_dem", "dsm.tif")) {
		keys = append(keys, "dsm")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_dem", "dtm.tif")) {
		keys = append(keys, "dtm")
	}
	if isRegularFile(filepath.Join(cropDir, "3d_tiles", "model", "tileset.json")) {
		keys = append(keys, "mesh")
	}
	if isRegularFile(filepath.Join(cropDir, "3d_tiles", "pointcloud", "tileset.json")) ||
		isRegularFile(filepath.Join(cropDir, "odm_georeferencing", "odm_georeferenced_model.laz")) {
		keys = append(keys, "pointcloud")
	}
	return keys
}

func populateDuplicateCropStatus(taskDir string, plan *CropExportPlan) {
	if plan == nil || !plan.HasClip {
		return
	}
	history, err := listCropExportsInDir(taskDir, "")
	if err != nil || len(history) == 0 {
		return
	}
	latest := history[0]
	plan.LatestCropDir = latest.DirName
	plan.LatestCropLabel = latest.ShortLabel
	plan.LatestDoneKeys = detectExportedCropKeys(latest.FullPath)

	curHash := fileSHA256Trimmed(filepath.Join(taskDir, "clip.json"))
	latestHash := fileSHA256Trimmed(filepath.Join(latest.FullPath, "clip.json"))
	if curHash != "" && curHash == latestHash {
		plan.ClipMatchesLatest = true
	}
	if st, serr := os.Stat(filepath.Join(taskDir, "splat_source.ply")); serr == nil {
		if st.ModTime().UnixMilli() > latest.ModTimeMs {
			plan.SourceSplatNewer = true
		}
	}
}

func isValidCroppedSiblingName(baseName, dirName string) bool {
	if baseName == "" || dirName == "" || dirName == "." || dirName == ".." {
		return false
	}
	if strings.ContainsAny(dirName, `/\:*?"<>|`) || strings.ContainsRune(dirName, '\x00') {
		return false
	}
	lowerName := strings.ToLower(dirName)
	if strings.HasSuffix(lowerName, ".tmp") {
		return false
	}
	lowerBase := strings.ToLower(baseName)
	exactPrefix := lowerBase + "-cropped"
	return lowerName == exactPrefix || (strings.HasPrefix(lowerName, exactPrefix+"-") && len(lowerName) > len(exactPrefix)+1)
}

func countDoneInReadme(readmePath string) int {
	raw, err := os.ReadFile(readmePath)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "[done]") {
			count++
		}
	}
	return count
}

func listCropExportsInDir(taskDir, activeCropDir string) ([]CropExportHistoryEntry, error) {
	parent := filepath.Dir(taskDir)
	baseName := filepath.Base(taskDir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, fmt.Errorf("扫描裁剪副本目录失败: %w", err)
	}
	prefix := baseName + "-"
	out := make([]CropExportHistoryEntry, 0)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !isValidCroppedSiblingName(baseName, name) {
			continue
		}
		fullPath := filepath.Join(parent, name)
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		bytes, files := dirSizeAndFiles(fullPath)
		shortLabel := name
		if len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			shortLabel = name[len(prefix):]
		}
		out = append(out, CropExportHistoryEntry{
			DirName:       name,
			FullPath:      fullPath,
			ShortLabel:    shortLabel,
			ModTimeMs:     info.ModTime().UnixMilli(),
			ExportedBytes: bytes,
			FileCount:     files,
			DoneCount:     countDoneInReadme(filepath.Join(fullPath, "README_cropped.txt")),
			Has3DTiles:    isRegularFile(filepath.Join(fullPath, "3d_tiles", "model", "tileset.json")),
			HasSplat:      isRegularFile(filepath.Join(fullPath, "splat_tiles", "tileset.json")),
			HasPointCloud: isRegularFile(filepath.Join(fullPath, "3d_tiles", "pointcloud", "tileset.json")),
			HasOrthoTiles: hasAnyZoomDir(filepath.Join(fullPath, "orthophoto_tiles")),
			HasDsmTiles:   isRegularFile(filepath.Join(fullPath, "terrain_tiles", "dsm", "layer.json")),
			HasDtmTiles:   isRegularFile(filepath.Join(fullPath, "terrain_tiles", "dtm", "layer.json")),
			IsActive:      activeCropDir != "" && name == activeCropDir,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModTimeMs != out[j].ModTimeMs {
			return out[i].ModTimeMs > out[j].ModTimeMs
		}
		return out[i].DirName > out[j].DirName
	})
	return out, nil
}

func validateActiveCropExportDir(dataDir, taskDir, dirName string) error {
	cleanName := strings.TrimSpace(dirName)
	if !isValidCroppedSiblingName(filepath.Base(taskDir), cleanName) {
		return errors.New("非法的裁剪副本目录名")
	}
	cleanDataDir := filepath.Clean(dataDir)
	if cleanDataDir == "" || cleanDataDir == "." {
		return errors.New("数据目录未初始化")
	}
	target := filepath.Clean(filepath.Join(cleanDataDir, cleanName))
	if filepath.Dir(target) != cleanDataDir || filepath.Base(target) != cleanName {
		return errors.New("裁剪副本路径超出允许范围")
	}
	if !strings.EqualFold(filepath.Clean(filepath.Dir(taskDir)), cleanDataDir) {
		return errors.New("任务目录与数据目录不一致")
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("裁剪副本目录不存在：%s", cleanName)
		}
		return fmt.Errorf("无法访问裁剪副本目录: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("目标路径不是目录：%s", cleanName)
	}
	return nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dirSizeAndFiles(dir string) (int64, int) {
	var total int64
	var count int
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
			count++
		}
		return nil
	})
	return total, count
}
