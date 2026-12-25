//go:build offline

package updater

// OfflineBuild 标识当前是否为内网离线发行版（关闭在线更新默认源）。
const OfflineBuild = true

// DefaultAppManifestURL 在离线发行版中置空，避免二进制残留外部发布地址。
const DefaultAppManifestURL = ""

// DefaultSplatManifestURL 在离线发行版中置空，避免二进制残留外部发布地址。
const DefaultSplatManifestURL = ""
