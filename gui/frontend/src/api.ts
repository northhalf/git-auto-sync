export interface GlobalSettingsDTO {
  syncInterval: number | null;
  debounce: number | null;
  gitExec: string | null;
  envs: string[];
  defaultSyncInterval: number;
  defaultDebounce: number;
  defaultGitExec: string;
}

export interface RepoItemDTO {
  path: string;
  name: string;
  status: "running" | "paused" | "unknown";
  stage?: string;
  pauseReason?: string;
  lastSyncedAt?: string;
  lastSyncedLabel: string;
  localSyncInterval: number | null;
  localDebounce: number | null;
  localGitExec: string | null;
  effectiveSyncInterval: number;
  effectiveDebounce: number;
  effectiveGitExec: string;
}

export interface DashboardData {
  daemonStatus: "running" | "not running" | "not installed" | "unknown";
  ipcConnected: boolean;
  daemonPid?: number;
  logPath: string;
  globalSettings: GlobalSettingsDTO;
  repos: RepoItemDTO[];
}

export interface SaveGlobalSettingsInput {
  syncInterval: number | null;
  debounce: number | null;
  gitExec: string | null;
  envs: string[];
}

export interface SaveRepoSettingsInput {
  repoPath: string;
  syncInterval: number | null;
  debounce: number | null;
  gitExec: string | null;
}

interface WailsAppBridge {
  GetDashboard(): Promise<DashboardData>;
  BrowseDirectory(): Promise<string>;
  AddRepo(repoPath: string): Promise<void>;
  RemoveRepo(repoPath: string): Promise<void>;
  SyncRepoNow(repoPath: string): Promise<void>;
  ResumeRepo(repoPath: string): Promise<void>;
  StartDaemon(): Promise<void>;
  StopDaemon(): Promise<void>;
  RestartDaemon(): Promise<void>;
  UninstallDaemon(): Promise<void>;
  SaveGlobalSettings(input: SaveGlobalSettingsInput): Promise<void>;
  SaveRepoSettings(input: SaveRepoSettingsInput): Promise<void>;
  GetDaemonLogs(limit: number): Promise<string[]>;
}

declare global {
  interface Window {
    go?: {
      main?: {
        App?: WailsAppBridge;
      };
    };
  }
}

function app(): WailsAppBridge {
  const bridge = window.go?.main?.App;
  if (!bridge) {
    throw new Error("Wails backend bridge is not available");
  }
  return bridge;
}

export const api = {
  getDashboard: () => app().GetDashboard(),
  browseDirectory: () => app().BrowseDirectory(),
  addRepo: (repoPath: string) => app().AddRepo(repoPath),
  removeRepo: (repoPath: string) => app().RemoveRepo(repoPath),
  syncRepoNow: (repoPath: string) => app().SyncRepoNow(repoPath),
  resumeRepo: (repoPath: string) => app().ResumeRepo(repoPath),
  startDaemon: () => app().StartDaemon(),
  stopDaemon: () => app().StopDaemon(),
  restartDaemon: () => app().RestartDaemon(),
  uninstallDaemon: () => app().UninstallDaemon(),
  saveGlobalSettings: (input: SaveGlobalSettingsInput) => app().SaveGlobalSettings(input),
  saveRepoSettings: (input: SaveRepoSettingsInput) => app().SaveRepoSettings(input),
  getDaemonLogs: (limit: number) => app().GetDaemonLogs(limit),
};
