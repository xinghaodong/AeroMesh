// 文件说明：NodeODX data/tasks.json 保护与孤儿目录误删防护模块。
// 核心职责：
// 1. 每次启动 NodeODX 前扫描 DataDir 下全部真实任务目录，补写进 data/tasks.json（标记为已完成 code=40），
//    防止因 taskkill/断电/崩溃导致 NodeODX 未及落盘而在下次启动时把新成品当成“孤儿目录”彻底删光；
// 2. 同时剔除磁盘上已不存在的陈旧条目，保持 data/tasks.json 精简。

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

const (
	// Keep finished tasks & uploads effectively forever (100 years in minutes) inside desktop workbench.
	// Never pass 0 because upstream NodeODM/NodeODX treats low/zero values inconsistently across versions.
	DisableCleanupMinutes = "52560000"
)

var uuidDirRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type nodeODXTaskDump struct {
	UUID           string            `json:"uuid"`
	Name           string            `json:"name"`
	DateCreated    int64             `json:"dateCreated"`
	ProcessingTime int64             `json:"processingTime"`
	Status         nodeODXTaskStatus `json:"status"`
	Options        []any             `json:"options"`
	ImagesCount    int               `json:"imagesCount"`
	Progress       float64           `json:"progress"`
}

type nodeODXTaskStatus struct {
	Code int `json:"code"`
}

// SyncNodeODXTasksDump ensures every existing UUID task directory inside dataDir is registered
// in dataDir/tasks.json so NodeODX startup orphan-cleanup never deletes user reconstruction outputs.
func SyncNodeODXTasksDump(dataDir string) error {
	cleanData := filepath.Clean(dataDir)
	if err := os.MkdirAll(cleanData, 0o755); err != nil {
		return err
	}

	dumpPath := filepath.Join(cleanData, "tasks.json")
	existing := make(map[string]map[string]any)
	if raw, err := os.ReadFile(dumpPath); err == nil {
		var list []map[string]any
		if uerr := json.Unmarshal(raw, &list); uerr == nil {
			for _, item := range list {
				if u, ok := item["uuid"].(string); ok && u != "" {
					existing[u] = item
				}
			}
		}
	}

	entries, err := os.ReadDir(cleanData)
	if err != nil {
		return err
	}

	nowMs := time.Now().UnixMilli()
	var uuids []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !uuidDirRe.MatchString(name) {
			continue
		}
		uuids = append(uuids, name)
	}
	sort.Strings(uuids)

	out := make([]any, 0, len(uuids))
	for _, u := range uuids {
		if prev, ok := existing[u]; ok {
			// Refresh dateCreated so even an older dump is never purged by NodeODX age checks.
			if st, sok := prev["status"].(map[string]any); sok {
				if code, cok := st["code"].(float64); cok && int(code) == 40 {
					prev["dateCreated"] = nowMs
				}
			}
			out = append(out, prev)
			continue
		}
		out = append(out, nodeODXTaskDump{
			UUID:           u,
			Name:           u,
			DateCreated:    nowMs,
			ProcessingTime: 0,
			Status:         nodeODXTaskStatus{Code: 40},
			Options:        []any{},
			ImagesCount:    0,
			Progress:       100,
		})
	}

	rawOut, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := dumpPath + ".tmp"
	if err := os.WriteFile(tmpPath, rawOut, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, dumpPath)
}
