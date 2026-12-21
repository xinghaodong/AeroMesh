package main

import (
	"aeromesh/internal/tasks"
	"runtime"
	"strings"
	"testing"
)

func TestAppTaskSinkDetectFinishedTransitions(t *testing.T) {
	sink := &appTaskSink{
		lastStatus: map[string]tasks.TaskState{
			"done-old":  tasks.StateCompleted,
			"run-1":     tasks.StateRunning,
			"cancel-1":  tasks.StateRunning,
			"failing-1": tasks.StateQueued,
		},
	}

	got := sink.detectFinishedTransitions([]tasks.TaskRecord{
		{ID: "done-old", Name: "历史任务", Status: tasks.StateCompleted},
		{ID: "run-1", Name: "测区A", Status: tasks.StateCompleted, Has3DTiles: true},
		{ID: "cancel-1", Name: "取消任务", Status: tasks.StateCanceled},
		{ID: "failing-1", Name: "测区B", Status: tasks.StateFailed, Error: "disk full"},
	})

	if len(got) != 2 {
		t.Fatalf("expected 2 transitions, got %d (%+v)", len(got), got)
	}
	if got[0].ID != "run-1" || got[1].ID != "failing-1" {
		t.Fatalf("unexpected transitioned tasks: %+v", got)
	}

	// Second snapshot with identical terminal states must not re-notify.
	again := sink.detectFinishedTransitions([]tasks.TaskRecord{
		{ID: "done-old", Name: "历史任务", Status: tasks.StateCompleted},
		{ID: "run-1", Name: "测区A", Status: tasks.StateCompleted, Has3DTiles: true},
		{ID: "cancel-1", Name: "取消任务", Status: tasks.StateCanceled},
		{ID: "failing-1", Name: "测区B", Status: tasks.StateFailed, Error: "disk full"},
	})
	if len(again) != 0 {
		t.Fatalf("expected 0 duplicate transitions, got %d", len(again))
	}
}

func TestBuildTaskNotificationContent(t *testing.T) {
	title, body := buildTaskNotificationContent(tasks.TaskRecord{
		Name:          "测试1",
		Status:        tasks.StateCompleted,
		Has3DTiles:    true,
		HasDSM:        true,
		HasOrthophoto: true,
	})
	if title != "建模完成：测试1" {
		t.Fatalf("unexpected title: %q", title)
	}
	if body != "已生成：3D Tiles、DSM、正射 DOM" {
		t.Fatalf("unexpected body: %q", body)
	}

	failTitle, failBody := buildTaskNotificationContent(tasks.TaskRecord{
		Name:   "测试2",
		Status: tasks.StateFailed,
		Error:  strings.Repeat("错", 150),
	})
	if failTitle != "建模失败：测试2" {
		t.Fatalf("unexpected fail title: %q", failTitle)
	}
	if !strings.HasSuffix(failBody, "...") || len([]rune(failBody)) != 123 {
		t.Fatalf("expected truncated error body of 123 runes, got len=%d (%q)", len([]rune(failBody)), failBody)
	}
}

func TestBuildQuitConfirmMessage(t *testing.T) {
	if got := buildQuitConfirmMessage(0, 0, false); got != "确定要退出 AeroMesh 吗？" {
		t.Fatalf("unexpected empty message: %q", got)
	}
	got := buildQuitConfirmMessage(2, 1, true)
	if !strings.Contains(got, "2 个建模任务") || !strings.Contains(got, "1 个地形切片任务") || !strings.Contains(got, "1 个引擎下载/安装任务") {
		t.Fatalf("unexpected active work message: %q", got)
	}
}

func TestNotificationThreadID(t *testing.T) {
	got := notificationThreadID("aeromesh-tasks")
	if runtime.GOOS == "windows" {
		if got != "" {
			t.Fatalf("expected empty ThreadID on windows to avoid malformed Wails toast header, got %q", got)
		}
	} else if got != "aeromesh-tasks" {
		t.Fatalf("expected ThreadID to be preserved on %s, got %q", runtime.GOOS, got)
	}
}
