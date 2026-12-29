//go:build windows

// 文件说明：Windows 单实例互斥锁单元测试。
// 核心职责：验证首次获取成功、进程内重复获取被拒、释放后可再次获取。

package main

import "testing"

func TestSingleInstanceMutexBlocksSecondAcquire(t *testing.T) {
	first, ok := acquireSingleInstanceLock()
	if !ok {
		t.Skip("single instance consumed by another running AeroMesh instance")
	}
	defer first.Release()

	if second, ok2 := acquireSingleInstanceLock(); ok2 {
		if second != nil {
			second.Release()
		}
		t.Fatal("expected second acquire to be rejected while first lock is held")
	}

	first.Release()
	third, ok3 := acquireSingleInstanceLock()
	if !ok3 {
		t.Fatal("expected acquire to succeed after release")
	}
	third.Release()
}
