//go:build !offline

package updater

// OfflineBuild 标识当前是否为内网离线发行版（关闭在线更新默认源）。
const OfflineBuild = false

// DefaultAppManifestURL 是官方桌面客户端更新清单的默认地址。
const DefaultAppManifestURL = "https://github.com/xinghaodong/AeroMesh/releases/latest/download/app-manifest.json"

// DefaultSplatManifestURL 是官方高斯泼溅扩展包清单的默认地址。
const DefaultSplatManifestURL = "https://github.com/xinghaodong/AeroMesh/releases/latest/download/splat-manifest.json"
