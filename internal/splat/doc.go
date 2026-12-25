// 文件说明：splat 包提供高斯泼溅（3DGS）预处理与地理锚点辅助能力。
// 核心职责：
// 1. 直接解析 OpenSfM 输出的 reconstruction.json 与 reference_lla.json（不依赖已清理的 undistorted/、features/、matches/）；
// 2. 将相机内参/畸变、外参（轴角→四元数）与稀疏点云导出为 COLMAP 文本格式 sparse/0/{cameras,images,points3D}.txt；
// 3. 提供几何投影校验工具，用于确认转换后稀疏点位于相机前方并落在成像区域内。
package splat
