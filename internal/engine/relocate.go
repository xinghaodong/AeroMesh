// 文件说明：便携版 ODX/NodeODX 运行时发现、路径重定位与纯净环境构造模块。
// 核心职责：
// 1. DiscoverEngineRoot：按 active.json 指针或目录约定识别合法引擎目录（自动跳过 .staging 临时目录）；
// 2. RelocateODXVenv：重写 pyvenv.cfg、cv2/config.py 等 3 个文件，使解压到任意盘符的 Python 虚拟环境立刻可用；
// 3. BuildCleanEnv：剔除宿主机残留的 PYTHONHOME/GDAL_DATA/PROJ_LIB 等环境变量，确保零冲突运行。

package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// ValidatePortableEngineRoot verifies that root contains a valid odx/ runtime.
// nodeodx/ is optional so both legacy packages (with nodeodx/) and slim v0.2.0+ packages work seamlessly.
func ValidatePortableEngineRoot(root string) (odxDir string, nodeodxDir string, err error) {
	clean := filepath.Clean(strings.TrimSpace(root))
	if clean == "" || clean == "." {
		return "", "", errors.New("引擎目录不能为空")
	}

	odxDir = filepath.Join(clean, "odx")
	candidateNode := filepath.Join(clean, "nodeodx")
	if info, serr := os.Stat(candidateNode); serr == nil && info.IsDir() {
		nodeodxDir = candidateNode
	}

	var required []string
	if runtime.GOOS == "windows" {
		required = []string{
			filepath.Join(odxDir, "run.py"),
			filepath.Join(odxDir, "venv", "Scripts", "python.exe"),
			filepath.Join(odxDir, "SuperBuild", "install", "bin", "PoissonRecon.exe"),
			filepath.Join(odxDir, "SuperBuild", "install", "bin", "Obj2Tiles.exe"),
			filepath.Join(odxDir, "SuperBuild", "install", "bin", "ktx.dll"),
		}
	} else {
		required = []string{
			filepath.Join(odxDir, "run.py"),
		}
	}

	for _, f := range required {
		info, statErr := os.Stat(f)
		if statErr != nil || info.IsDir() {
			return "", "", fmt.Errorf("缺少关键引擎文件: %s", f)
		}
	}
	return odxDir, nodeodxDir, nil
}

// DiscoverEngineRoot searches active.json pointer, activeEngine subdir, direct enginesDir, or sorted subdirs for a valid portable root.
func DiscoverEngineRoot(enginesDir, activeEngine string) string {
	cleanEngines := filepath.Clean(enginesDir)
	candidates := make([]string, 0, 10)

	if ptr, err := LoadActivePointer(cleanEngines); err == nil {
		if ptr.Current != "" {
			candidates = append(candidates, filepath.Join(cleanEngines, ptr.Current))
		}
		if ptr.Previous != "" {
			candidates = append(candidates, filepath.Join(cleanEngines, ptr.Previous))
		}
	}
	if activeEngine != "" && IsValidVersionName(activeEngine) {
		candidates = append(candidates, filepath.Join(cleanEngines, activeEngine))
	}
	candidates = append(candidates, cleanEngines)

	if entries, err := os.ReadDir(cleanEngines); err == nil {
		var dirs []string
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, filepath.Join(cleanEngines, e.Name()))
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
		candidates = append(candidates, dirs...)
	}

	for _, c := range candidates {
		if _, _, err := ValidatePortableEngineRoot(c); err == nil {
			return filepath.Clean(c)
		}
	}
	return ""
}

// RelocateODXVenv rewrites the 3 hardcoded Python/OpenCV path files inside odxDir to match current location.
func RelocateODXVenv(odxDir string) error {
	cleanODX := filepath.Clean(odxDir)
	venvDir := filepath.Join(cleanODX, "venv")
	sbBin := filepath.Join(cleanODX, "SuperBuild", "install", "bin")
	cv2Dir := filepath.Join(venvDir, "Lib", "site-packages", "cv2")

	if err := os.MkdirAll(venvDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cv2Dir, 0o755); err != nil {
		return err
	}

	pyvenvContent := fmt.Sprintf("home = %s\r\ninclude-system-site-packages = false\r\n", filepath.Join(venvDir, "Scripts"))
	pyExtDir := filepath.Join(venvDir, "lib", "site-packages", "cv2", "python-3.12")
	// Python 源码里统一用 r"..." 原始字符串，避免路径拼接逃逸；Windows 路径不允许包含双引号或换行。
	if strings.ContainsAny(sbBin, "\"\r\n") || strings.ContainsAny(pyExtDir, "\"\r\n") {
		return errors.New("引擎路径包含无法写入 Python 配置的非法字符")
	}
	configContent := fmt.Sprintf("BINARIES_PATHS = [r\"%s\"] + BINARIES_PATHS\r\n", sbBin)
	config312Content := fmt.Sprintf("PYTHON_EXTENSIONS_PATHS = [r\"%s\"] + PYTHON_EXTENSIONS_PATHS\r\n", pyExtDir)

	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte(pyvenvContent), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cv2Dir, "config.py"), []byte(configContent), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cv2Dir, "config-3.12.py"), []byte(config312Content), 0o644); err != nil {
		return err
	}
	return nil
}

// BuildCleanEnv constructs an isolated OS environment blocking host Python/GDAL/PROJ contamination.
func BuildCleanEnv(odxDir, workDir string, ktx2Threads int) ([]string, error) {
	return BuildODXEnv(odxDir, workDir, ktx2Threads)
}

// BuildODXEnv constructs the complete runtime environment needed to run odx/run.py directly
// without cmd.exe or win32env.bat, isolating TEMP/APPDATA/PROGRAMDATA into workDir.
func BuildODXEnv(odxDir, workDir string, ktx2Threads int) ([]string, error) {
	if ktx2Threads <= 0 {
		ktx2Threads = 1
	}
	cleanODX := filepath.Clean(odxDir)
	cleanWork := filepath.Clean(workDir)
	tmpDir := filepath.Join(cleanWork, "tmp")
	rtDir := filepath.Join(cleanWork, ".runtime")
	localAppData := filepath.Join(rtDir, "localappdata")
	appData := filepath.Join(rtDir, "appdata")
	programData := filepath.Join(rtDir, "programdata")
	pycacheDir := filepath.Join(programData, "ODM", "pycache")

	for _, d := range []string{tmpDir, localAppData, appData, programData, pycacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}

	cores := runtime.NumCPU()
	if cores <= 0 {
		cores = 4
	}

	var envMap map[string]string
	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		sys32 := filepath.Join(sysRoot, "system32")
		venvDir := filepath.Join(cleanODX, "venv")
		sbBin := filepath.Join(cleanODX, "SuperBuild", "install", "bin")
		osfmBin := filepath.Join(sbBin, "opensfm", "bin")
		gdalBase := filepath.Join(venvDir, "Lib", "site-packages", "osgeo")
		pathVal := strings.Join([]string{
			filepath.Join(venvDir, "Scripts"),
			gdalBase,
			sbBin,
			osfmBin,
			sys32,
			sysRoot,
			filepath.Join(sys32, "Wbem"),
			filepath.Join(sys32, "WindowsPowerShell", "v1.0"),
		}, ";")
		envMap = map[string]string{
			"SystemRoot":                sysRoot,
			"WINDIR":                    sysRoot,
			"ComSpec":                   filepath.Join(sys32, "cmd.exe"),
			"PATHEXT":                   ".COM;.EXE;.BAT;.CMD;.MSC",
			"OS":                        "Windows_NT",
			"PROCESSOR_ARCHITECTURE":    "AMD64",
			"NUMBER_OF_PROCESSORS":      strconv.Itoa(cores),
			"PATH":                      pathVal,
			"TEMP":                      tmpDir,
			"TMP":                       tmpDir,
			"USERPROFILE":               rtDir,
			"LOCALAPPDATA":              localAppData,
			"APPDATA":                   appData,
			"PROGRAMDATA":               programData,
			"ODMBASE":                   cleanODX + string(filepath.Separator),
			"GDALBASE":                  gdalBase,
			"GDAL_DATA":                 filepath.Join(gdalBase, "data", "gdal"),
			"GDAL_DRIVER_PATH":          filepath.Join(gdalBase, "gdalplugins"),
			"OSFMBASE":                  osfmBin,
			"SBBIN":                     sbBin,
			"PDAL_DRIVER_PATH":          sbBin,
			"PROJ_LIB":                  filepath.Join(venvDir, "Lib", "site-packages", "rasterio", "proj_data"),
			"VIRTUAL_ENV":               venvDir,
			"PYENVCFG":                  filepath.Join(venvDir, "pyvenv.cfg"),
			"PYTHONPYCACHEPREFIX":       pycacheDir,
			"PYTHONUTF8":                "1",
			"OBJ2TILES_KTX":             filepath.Join(sbBin, "ktx.dll"),
			"ODM_3D_TILES_LEAF":         "32",
			"ODM_3D_TILES_MAX_FINEST":   "8",
			"ODM_3D_TILES_KTX2_THREADS": strconv.Itoa(ktx2Threads),
		}
	} else {
		sbBin := filepath.Join(cleanODX, "SuperBuild", "install", "bin")
		envMap = map[string]string{
			"PATH":                      sbBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME":                      rtDir,
			"TMPDIR":                    tmpDir,
			"PYTHONUTF8":                "1",
			"OBJ2TILES_KTX":             filepath.Join(sbBin, "libktx.so"),
			"ODM_3D_TILES_LEAF":         "32",
			"ODM_3D_TILES_MAX_FINEST":   "8",
			"ODM_3D_TILES_KTX2_THREADS": strconv.Itoa(ktx2Threads),
		}
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+envMap[k])
	}
	return out, nil
}
