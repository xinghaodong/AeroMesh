// Package updater handles manifest verification, resumable downloads, SHA-256 checks, and rollbacks.
// 包说明：负责引擎与客户端清单拉取、HTTP 断点续传、SHA-256 校验、防 ZipSlip 解压及多版本升降级回滚。
package updater
