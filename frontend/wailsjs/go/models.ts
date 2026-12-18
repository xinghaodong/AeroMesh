export namespace config {
	
	export class AppConfig {
	    enginesDir: string;
	    workDir: string;
	    activeEngine?: string;
	    maxConcurrency: number;
	    ktx2Threads: number;
	    parallelQueue: number;
	    preventSleep: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AppConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enginesDir = source["enginesDir"];
	        this.workDir = source["workDir"];
	        this.activeEngine = source["activeEngine"];
	        this.maxConcurrency = source["maxConcurrency"];
	        this.ktx2Threads = source["ktx2Threads"];
	        this.parallelQueue = source["parallelQueue"];
	        this.preventSleep = source["preventSleep"];
	    }
	}
	export class HardwareProfile {
	    cpuCores: number;
	    totalRamGb: number;
	
	    static createFrom(source: any = {}) {
	        return new HardwareProfile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.cpuCores = source["cpuCores"];
	        this.totalRamGb = source["totalRamGb"];
	    }
	}
	export class Paths {
	    appDir: string;
	    configDir: string;
	    enginesDir: string;
	    workDir: string;
	    dataDir: string;
	    tmpDir: string;
	    platform: string;
	    arch: string;
	
	    static createFrom(source: any = {}) {
	        return new Paths(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.appDir = source["appDir"];
	        this.configDir = source["configDir"];
	        this.enginesDir = source["enginesDir"];
	        this.workDir = source["workDir"];
	        this.dataDir = source["dataDir"];
	        this.tmpDir = source["tmpDir"];
	        this.platform = source["platform"];
	        this.arch = source["arch"];
	    }
	}
	export class ResourcePlan {
	    hardware: HardwareProfile;
	    autoQueue: boolean;
	    autoThreads: boolean;
	    maxAllowedQueue: number;
	    maxAllowedThreads: number;
	    effectiveParallelQueue: number;
	    effectiveMaxConcurrency: number;
	    effectiveKtx2Threads: number;
	    warning?: string;
	    summary: string;
	
	    static createFrom(source: any = {}) {
	        return new ResourcePlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hardware = this.convertValues(source["hardware"], HardwareProfile);
	        this.autoQueue = source["autoQueue"];
	        this.autoThreads = source["autoThreads"];
	        this.maxAllowedQueue = source["maxAllowedQueue"];
	        this.maxAllowedThreads = source["maxAllowedThreads"];
	        this.effectiveParallelQueue = source["effectiveParallelQueue"];
	        this.effectiveMaxConcurrency = source["effectiveMaxConcurrency"];
	        this.effectiveKtx2Threads = source["effectiveKtx2Threads"];
	        this.warning = source["warning"];
	        this.summary = source["summary"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace engine {
	
	export class InstalledVersion {
	    version: string;
	    engineType: string;
	    sha256?: string;
	    notes?: string;
	    installedAt: number;
	    path: string;
	    isActive: boolean;
	    isPrevious: boolean;
	    sizeBytes: number;
	
	    static createFrom(source: any = {}) {
	        return new InstalledVersion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.engineType = source["engineType"];
	        this.sha256 = source["sha256"];
	        this.notes = source["notes"];
	        this.installedAt = source["installedAt"];
	        this.path = source["path"];
	        this.isActive = source["isActive"];
	        this.isPrevious = source["isPrevious"];
	        this.sizeBytes = source["sizeBytes"];
	    }
	}
	export class Status {
	    state: string;
	    backend: string;
	    port: number;
	    pid: number;
	    engineRoot: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new Status(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.state = source["state"];
	        this.backend = source["backend"];
	        this.port = source["port"];
	        this.pid = source["pid"];
	        this.engineRoot = source["engineRoot"];
	        this.error = source["error"];
	    }
	}

}

export namespace main {
	
	export class AppOverview {
	    appName: string;
	    version: string;
	    config: config.AppConfig;
	    paths: config.Paths;
	    plan: config.ResourcePlan;
	    engineStatus: engine.Status;
	    discoveredRoot: string;
	    engineLogs: string[];
	    tasks: tasks.TaskRecord[];
	
	    static createFrom(source: any = {}) {
	        return new AppOverview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.appName = source["appName"];
	        this.version = source["version"];
	        this.config = this.convertValues(source["config"], config.AppConfig);
	        this.paths = this.convertValues(source["paths"], config.Paths);
	        this.plan = this.convertValues(source["plan"], config.ResourcePlan);
	        this.engineStatus = this.convertValues(source["engineStatus"], engine.Status);
	        this.discoveredRoot = source["discoveredRoot"];
	        this.engineLogs = source["engineLogs"];
	        this.tasks = this.convertValues(source["tasks"], tasks.TaskRecord);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace tasks {
	
	export class TaskRecord {
	    id: string;
	    nodeUuid?: string;
	    name: string;
	    photoDir: string;
	    preset: string;
	    status: string;
	    progress: number;
	    uploadDone: number;
	    uploadTotal: number;
	    imagesCount: number;
	    createdAt: number;
	    finishedAt?: number;
	    error?: string;
	    outputDir?: string;
	    has3DTiles: boolean;
	    hasDsm: boolean;
	    hasDtm: boolean;
	    hasOrthophoto: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.nodeUuid = source["nodeUuid"];
	        this.name = source["name"];
	        this.photoDir = source["photoDir"];
	        this.preset = source["preset"];
	        this.status = source["status"];
	        this.progress = source["progress"];
	        this.uploadDone = source["uploadDone"];
	        this.uploadTotal = source["uploadTotal"];
	        this.imagesCount = source["imagesCount"];
	        this.createdAt = source["createdAt"];
	        this.finishedAt = source["finishedAt"];
	        this.error = source["error"];
	        this.outputDir = source["outputDir"];
	        this.has3DTiles = source["has3DTiles"];
	        this.hasDsm = source["hasDsm"];
	        this.hasDtm = source["hasDtm"];
	        this.hasOrthophoto = source["hasOrthophoto"];
	    }
	}

}

export namespace updater {
	
	export class AppManifest {
	    version: string;
	    minEngineVersion?: string;
	    platform: string;
	    arch: string;
	    size: number;
	    sha256: string;
	    urls: string[];
	    notes?: string;
	
	    static createFrom(source: any = {}) {
	        return new AppManifest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.minEngineVersion = source["minEngineVersion"];
	        this.platform = source["platform"];
	        this.arch = source["arch"];
	        this.size = source["size"];
	        this.sha256 = source["sha256"];
	        this.urls = source["urls"];
	        this.notes = source["notes"];
	    }
	}
	export class AppUpdateCheck {
	    currentVersion: string;
	    hasUpdate: boolean;
	    manifest?: AppManifest;
	    checkedAt: number;
	    offlineOrError?: string;
	
	    static createFrom(source: any = {}) {
	        return new AppUpdateCheck(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.currentVersion = source["currentVersion"];
	        this.hasUpdate = source["hasUpdate"];
	        this.manifest = this.convertValues(source["manifest"], AppManifest);
	        this.checkedAt = source["checkedAt"];
	        this.offlineOrError = source["offlineOrError"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class EngineManifest {
	    schemaVersion: number;
	    version: string;
	    engineType: string;
	    platform: string;
	    arch: string;
	    minAppVersion?: string;
	    size: number;
	    unpackedSize: number;
	    sha256: string;
	    urls: string[];
	    notes?: string;
	
	    static createFrom(source: any = {}) {
	        return new EngineManifest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schemaVersion = source["schemaVersion"];
	        this.version = source["version"];
	        this.engineType = source["engineType"];
	        this.platform = source["platform"];
	        this.arch = source["arch"];
	        this.minAppVersion = source["minAppVersion"];
	        this.size = source["size"];
	        this.unpackedSize = source["unpackedSize"];
	        this.sha256 = source["sha256"];
	        this.urls = source["urls"];
	        this.notes = source["notes"];
	    }
	}
	export class InstallResult {
	    version: string;
	    path: string;
	    sha256: string;
	    vcRedistNeeded: boolean;
	    vcRedistPath?: string;
	
	    static createFrom(source: any = {}) {
	        return new InstallResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.path = source["path"];
	        this.sha256 = source["sha256"];
	        this.vcRedistNeeded = source["vcRedistNeeded"];
	        this.vcRedistPath = source["vcRedistPath"];
	    }
	}

}

