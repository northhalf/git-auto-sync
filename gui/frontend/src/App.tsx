import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, DashboardData, RepoItemDTO } from "./api";
import { detectInitialLocale, getMessages, Locale } from "./i18n";

type Tab = "repos" | "settings" | "logs";
type Theme = "auto" | "light" | "dark";

interface EnvRow {
  key: string;
  value: string;
}

interface ToastState {
  text: string;
  isError?: boolean;
}

export function App() {
  const [tab, setTab] = useState<Tab>("repos");
  const [locale, setLocale] = useState<Locale>(detectInitialLocale);
  const [theme, setTheme] = useState<Theme>(() => {
    try {
      const saved = localStorage.getItem("gas-theme");
      if (saved === "light" || saved === "dark" || saved === "auto") return saved;
    } catch {
      // ignore storage failure
    }
    return "auto";
  });

  const t = useMemo(() => getMessages(locale), [locale]);

  const [dashboard, setDashboard] = useState<DashboardData | null>(null);
  const [busyKey, setBusyKey] = useState<string>("");
  const [toast, setToast] = useState<ToastState | null>(null);

  // Global settings draft state
  const [globalSync, setGlobalSync] = useState("");
  const [globalDebounce, setGlobalDebounce] = useState("");
  const [globalGitExec, setGlobalGitExec] = useState("");
  const [envRows, setEnvRows] = useState<EnvRow[]>([]);
  const settingsDirtyRef = useRef(false);

  // Modals
  const [editingRepo, setEditingRepo] = useState<RepoItemDTO | null>(null);
  const [repoSyncDraft, setRepoSyncDraft] = useState("");
  const [repoDebounceDraft, setRepoDebounceDraft] = useState("");
  const [repoGitExecDraft, setRepoGitExecDraft] = useState("");
  const [removingRepo, setRemovingRepo] = useState<RepoItemDTO | null>(null);
  const [confirmUninstallOpen, setConfirmUninstallOpen] = useState(false);

  // Logs view state
  const [logs, setLogs] = useState<string[]>([]);
  const [logLimit, setLogLimit] = useState(200);
  const [logFilter, setLogFilter] = useState("");
  const [autoRefreshLogs, setAutoRefreshLogs] = useState(true);

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    try {
      localStorage.setItem("gas-theme", theme);
    } catch {
      // ignore
    }
  }, [theme]);

  useEffect(() => {
    try {
      localStorage.setItem("gas-locale", locale);
    } catch {
      // ignore
    }
  }, [locale]);

  const showToast = useCallback((text: string, isError = false) => {
    setToast({ text, isError });
  }, []);

  useEffect(() => {
    if (!toast) return;
    const timer = window.setTimeout(() => setToast(null), 3500);
    return () => window.clearTimeout(timer);
  }, [toast]);

  const hydrateSettingsDraft = useCallback((data: DashboardData) => {
    const gs = data.globalSettings;
    setGlobalSync(gs.syncInterval != null ? String(gs.syncInterval) : "");
    setGlobalDebounce(gs.debounce != null ? String(gs.debounce) : "");
    setGlobalGitExec(gs.gitExec ?? "");
    setEnvRows(
      (gs.envs ?? []).map((item) => {
        const idx = item.indexOf("=");
        if (idx === -1) return { key: item, value: "" };
        return { key: item.slice(0, idx), value: item.slice(idx + 1) };
      }),
    );
    settingsDirtyRef.current = false;
  }, []);

  const loadDashboard = useCallback(
    async (syncDraft = false) => {
      try {
        const data = await api.getDashboard();
        setDashboard(data);
        if (syncDraft || !settingsDirtyRef.current) {
          hydrateSettingsDraft(data);
        }
      } catch (err) {
        showToast(String(err), true);
      }
    },
    [hydrateSettingsDraft, showToast],
  );

  const loadLogs = useCallback(async () => {
    try {
      const lines = await api.getDaemonLogs(logLimit);
      setLogs(lines);
    } catch (err) {
      showToast(String(err), true);
    }
  }, [logLimit, showToast]);

  useEffect(() => {
    void loadDashboard(true);
    const id = window.setInterval(() => {
      void loadDashboard(false);
    }, 5000);
    return () => window.clearInterval(id);
  }, [loadDashboard]);

  useEffect(() => {
    if (tab !== "logs") return;
    void loadLogs();
    if (!autoRefreshLogs) return;
    const id = window.setInterval(() => {
      void loadLogs();
    }, 3000);
    return () => window.clearInterval(id);
  }, [autoRefreshLogs, loadLogs, tab]);

  const runAction = async (key: string, fn: () => Promise<void>, successMsg: string) => {
    setBusyKey(key);
    try {
      await fn();
      showToast(successMsg);
      await loadDashboard(false);
    } catch (err) {
      showToast(String(err), true);
    } finally {
      setBusyKey("");
    }
  };

  const handleAddRepo = async () => {
    try {
      const selected = await api.browseDirectory();
      if (!selected) return;
      await runAction("add", () => api.addRepo(selected), t.repoAdded);
    } catch (err) {
      showToast(String(err), true);
    }
  };

  const openRepoConfig = (repo: RepoItemDTO) => {
    setEditingRepo(repo);
    setRepoSyncDraft(repo.localSyncInterval != null ? String(repo.localSyncInterval) : "");
    setRepoDebounceDraft(repo.localDebounce != null ? String(repo.localDebounce) : "");
    setRepoGitExecDraft(repo.localGitExec ?? "");
  };

  const parseOptionalPositiveInt = (raw: string): number | null => {
    const trimmed = raw.trim();
    if (trimmed === "") return null;
    if (!/^[1-9]\d*$/.test(trimmed)) {
      throw new Error(t.invalidPositiveInt);
    }
    const parsed = Number(trimmed);
    if (!Number.isSafeInteger(parsed) || parsed <= 0) {
      throw new Error(t.invalidPositiveInt);
    }
    return parsed;
  };

  const handleSaveRepoConfig = async () => {
    if (!editingRepo) return;
    setBusyKey("save-repo");
    try {
      await api.saveRepoSettings({
        repoPath: editingRepo.path,
        syncInterval: parseOptionalPositiveInt(repoSyncDraft),
        debounce: parseOptionalPositiveInt(repoDebounceDraft),
        gitExec: repoGitExecDraft.trim() === "" ? null : repoGitExecDraft.trim(),
      });
      setEditingRepo(null);
      showToast(t.settingsSaved);
      await loadDashboard(false);
    } catch (err) {
      showToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusyKey("");
    }
  };

  const handleSaveGlobalSettings = async () => {
    const envs = envRows
      .filter((r) => r.key.trim() !== "" || r.value !== "")
      .map((r) => `${r.key.trim()}=${r.value}`);

    setBusyKey("save-global");
    try {
      await api.saveGlobalSettings({
        syncInterval: parseOptionalPositiveInt(globalSync),
        debounce: parseOptionalPositiveInt(globalDebounce),
        gitExec: globalGitExec.trim() === "" ? null : globalGitExec.trim(),
        envs,
      });
      settingsDirtyRef.current = false;
      showToast(t.settingsSaved);
      await loadDashboard(true);
    } catch (err) {
      showToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusyKey("");
    }
  };

  const filteredLogs = useMemo(() => {
    const q = logFilter.trim().toLowerCase();
    if (!q) return logs;
    return logs.filter((line) => line.toLowerCase().includes(q));
  }, [logFilter, logs]);

  const daemonLabel = (status?: DashboardData["daemonStatus"]) => {
    switch (status) {
      case "running":
        return t.statusRunning;
      case "not running":
        return t.statusNotRunning;
      case "not installed":
        return t.statusNotInstalled;
      default:
        return t.statusUnknown;
    }
  };

  const daemonBadgeClass = (status?: DashboardData["daemonStatus"]) => {
    if (status === "running") return "badge success";
    if (status === "not running" || status === "not installed") return "badge warn";
    return "badge";
  };

  return (
    <div className="layout">
      <aside className="sidebar">
        <div>
          <div className="brand">
            <span
              className={`dot ${
                dashboard?.daemonStatus === "running"
                  ? "running"
                  : dashboard?.daemonStatus === "not running"
                    ? "stopped"
                    : ""
              }`}
            />
            <span>{t.brand}</span>
          </div>
          <nav className="nav">
            <button
              type="button"
              className={`nav-item ${tab === "repos" ? "active" : ""}`}
              onClick={() => setTab("repos")}
            >
              {t.navRepos}
            </button>
            <button
              type="button"
              className={`nav-item ${tab === "settings" ? "active" : ""}`}
              onClick={() => setTab("settings")}
            >
              {t.navSettings}
            </button>
            <button
              type="button"
              className={`nav-item ${tab === "logs" ? "active" : ""}`}
              onClick={() => setTab("logs")}
            >
              {t.navLogs}
            </button>
          </nav>
        </div>

        <div className="sidebar-footer">
          <div className="sidebar-controls">
            <button
              type="button"
              className="btn btn-sm"
              style={{ flex: 1 }}
              onClick={() => setLocale((prev) => (prev === "zh" ? "en" : "zh"))}
            >
              {t.langToggle}
            </button>
            <select
              aria-label={t.themeLabel}
              value={theme}
              onChange={(e) => setTheme(e.target.value as Theme)}
              style={{ padding: "4px 6px", fontSize: 12 }}
            >
              <option value="auto">{t.themeAuto}</option>
              <option value="light">{t.themeLight}</option>
              <option value="dark">{t.themeDark}</option>
            </select>
          </div>
          <p className="hint-text">{t.zeroOverheadHint}</p>
        </div>
      </aside>

      <main className="main">
        {tab === "repos" && (
          <>
            <section className="card toolbar">
              <div className="toolbar-left">
                <strong>{t.daemonService}:</strong>
                <span className={daemonBadgeClass(dashboard?.daemonStatus)}>
                  {daemonLabel(dashboard?.daemonStatus)}
                </span>
                <span className={`badge ${dashboard?.ipcConnected ? "success" : ""}`}>
                  {dashboard?.ipcConnected
                    ? `${t.ipcLive}${dashboard.daemonPid ? ` (PID ${dashboard.daemonPid})` : ""}`
                    : t.ipcOffline}
                </span>
              </div>
              <div className="toolbar-right">
                {dashboard?.daemonStatus !== "running" ? (
                  <button
                    type="button"
                    className="btn"
                    disabled={busyKey !== ""}
                    onClick={() => runAction("start", api.startDaemon, t.daemonStarted)}
                  >
                    {t.startDaemon}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="btn"
                    disabled={busyKey !== ""}
                    onClick={() => runAction("stop", api.stopDaemon, t.daemonStopped)}
                  >
                    {t.stopDaemon}
                  </button>
                )}
                <button
                  type="button"
                  className="btn"
                  disabled={busyKey !== ""}
                  onClick={() => runAction("restart", api.restartDaemon, t.daemonRestarted)}
                >
                  {t.restartDaemon}
                </button>
                <button
                  type="button"
                  className="btn"
                  disabled={busyKey !== ""}
                  onClick={() => void loadDashboard(false)}
                >
                  {t.refresh}
                </button>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={busyKey !== ""}
                  onClick={() => void handleAddRepo()}
                >
                  + {t.addRepo}
                </button>
              </div>
            </section>

            {!dashboard || dashboard.repos.length === 0 ? (
              <section className="card empty-state">
                <h3>{t.emptyReposTitle}</h3>
                <p>{t.emptyReposDesc}</p>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={busyKey !== ""}
                  onClick={() => void handleAddRepo()}
                >
                  + {t.addRepo}
                </button>
              </section>
            ) : (
              <div className="repo-list">
                {dashboard.repos.map((repo) => (
                  <article className="card repo-card" key={repo.path}>
                    <div className="repo-info">
                      <div className="repo-title-row">
                        <span className="repo-name">{repo.name}</span>
                        {repo.status === "running" && <span className="badge success">{t.repoRunning}</span>}
                        {repo.status === "paused" && (
                          <span className="badge warn">
                            {t.repoPaused}
                            {repo.pauseReason ? ` (${repo.pauseReason})` : ""}
                          </span>
                        )}
                        {repo.status === "unknown" && <span className="badge">{t.repoUnknown}</span>}
                      </div>
                      <div className="repo-path">{repo.path}</div>
                      <div className="repo-meta">
                        <span>
                          {t.lastSynced}: {repo.lastSyncedLabel || t.neverSynced}
                        </span>
                        <span>
                          {t.syncIntervalLabel}: {repo.effectiveSyncInterval} {t.minutesUnit}
                        </span>
                        <span>
                          {t.debounceLabel}: {repo.effectiveDebounce} {t.minutesUnit}
                        </span>
                      </div>
                    </div>

                    <div className="btn-group">
                      <button
                        type="button"
                        className="btn btn-sm"
                        disabled={busyKey !== ""}
                        onClick={() =>
                          runAction(`sync:${repo.path}`, () => api.syncRepoNow(repo.path), t.syncTriggered)
                        }
                      >
                        {t.syncNow}
                      </button>
                      {repo.status === "paused" && (
                        <button
                          type="button"
                          className="btn btn-sm btn-warn"
                          disabled={busyKey !== ""}
                          onClick={() =>
                            runAction(`resume:${repo.path}`, () => api.resumeRepo(repo.path), t.repoResumed)
                          }
                        >
                          {t.resumeRepo}
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn btn-sm"
                        disabled={busyKey !== ""}
                        onClick={() => openRepoConfig(repo)}
                      >
                        {t.configure}
                      </button>
                      <button
                        type="button"
                        className="btn btn-sm btn-danger"
                        disabled={busyKey !== ""}
                        onClick={() => setRemovingRepo(repo)}
                      >
                        {t.remove}
                      </button>
                    </div>
                  </article>
                ))}
              </div>
            )}
          </>
        )}

        {tab === "settings" && (
          <>
            <section className="card">
              <div className="section-header">
                <div>
                  <h2>{t.globalSyncSettings}</h2>
                  <p className="section-desc">{t.globalSyncHint}</p>
                </div>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={busyKey !== ""}
                  onClick={() => void handleSaveGlobalSettings()}
                >
                  {busyKey === "save-global" ? t.saving : t.save}
                </button>
              </div>
              <div className="form-grid">
                <div className="field">
                  <label htmlFor="global-sync">
                    {t.syncIntervalLabel} ({t.minutesUnit})
                  </label>
                  <input
                    id="global-sync"
                    type="number"
                    min={1}
                    placeholder={`${t.defaultPrefix}: ${dashboard?.globalSettings.defaultSyncInterval ?? 60}`}
                    value={globalSync}
                    onChange={(e) => {
                      settingsDirtyRef.current = true;
                      setGlobalSync(e.target.value);
                    }}
                  />
                </div>
                <div className="field">
                  <label htmlFor="global-debounce">
                    {t.debounceLabel} ({t.minutesUnit})
                  </label>
                  <input
                    id="global-debounce"
                    type="number"
                    min={1}
                    placeholder={`${t.defaultPrefix}: ${dashboard?.globalSettings.defaultDebounce ?? 10}`}
                    value={globalDebounce}
                    onChange={(e) => {
                      settingsDirtyRef.current = true;
                      setGlobalDebounce(e.target.value);
                    }}
                  />
                </div>
                <div className="field">
                  <label htmlFor="global-gitexec">{t.gitExecLabel}</label>
                  <input
                    id="global-gitexec"
                    type="text"
                    placeholder={`${t.defaultPrefix}: ${dashboard?.globalSettings.defaultGitExec ?? "git"}`}
                    value={globalGitExec}
                    onChange={(e) => {
                      settingsDirtyRef.current = true;
                      setGlobalGitExec(e.target.value);
                    }}
                  />
                </div>
              </div>
            </section>

            <section className="card">
              <div className="section-header">
                <div>
                  <h2>{t.envVarsTitle}</h2>
                  <p className="section-desc">{t.envVarsHint}</p>
                </div>
                <div className="btn-group">
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => {
                      settingsDirtyRef.current = true;
                      setEnvRows((prev) => [...prev, { key: "", value: "" }]);
                    }}
                  >
                    + {t.addEnv}
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    disabled={busyKey !== ""}
                    onClick={() => void handleSaveGlobalSettings()}
                  >
                    {t.save}
                  </button>
                </div>
              </div>

              {envRows.map((row, idx) => (
                <div className="env-row" key={idx}>
                  <input
                    type="text"
                    placeholder={t.envKeyPlaceholder}
                    value={row.key}
                    onChange={(e) => {
                      settingsDirtyRef.current = true;
                      const val = e.target.value;
                      setEnvRows((prev) => prev.map((r, i) => (i === idx ? { ...r, key: val } : r)));
                    }}
                  />
                  <input
                    type="text"
                    placeholder={t.envValPlaceholder}
                    value={row.value}
                    onChange={(e) => {
                      settingsDirtyRef.current = true;
                      const val = e.target.value;
                      setEnvRows((prev) => prev.map((r, i) => (i === idx ? { ...r, value: val } : r)));
                    }}
                  />
                  <button
                    type="button"
                    className="btn btn-sm btn-danger"
                    onClick={() => {
                      settingsDirtyRef.current = true;
                      setEnvRows((prev) => prev.filter((_, i) => i !== idx));
                    }}
                  >
                    {t.delete}
                  </button>
                </div>
              ))}
            </section>

            <section className="card">
              <div className="section-header">
                <div>
                  <h2>{t.serviceLifecycleTitle}</h2>
                  <p className="section-desc">{t.serviceLifecycleDesc}</p>
                </div>
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={busyKey !== ""}
                  onClick={() => setConfirmUninstallOpen(true)}
                >
                  {t.uninstallDaemon}
                </button>
              </div>
            </section>
          </>
        )}

        {tab === "logs" && (
          <section className="card" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div className="toolbar">
              <div className="toolbar-left">
                <strong>{t.logsTitle}</strong>
                <span className="repo-path">{dashboard?.logPath}</span>
              </div>
              <div className="toolbar-right">
                <input
                  type="search"
                  placeholder={t.filterPlaceholder}
                  value={logFilter}
                  onChange={(e) => setLogFilter(e.target.value)}
                />
                <select value={logLimit} onChange={(e) => setLogLimit(Number(e.target.value))}>
                  <option value={100}>100</option>
                  <option value={200}>200</option>
                  <option value={500}>500</option>
                </select>
                <label style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: 12 }}>
                  <input
                    type="checkbox"
                    checked={autoRefreshLogs}
                    onChange={(e) => setAutoRefreshLogs(e.target.checked)}
                  />
                  {t.autoRefresh}
                </label>
                <button type="button" className="btn btn-sm" onClick={() => void loadLogs()}>
                  {t.refresh}
                </button>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={async () => {
                    try {
                      await navigator.clipboard.writeText(filteredLogs.join("\n"));
                      showToast(t.logsCopied);
                    } catch {
                      showToast(t.copyLogsFailed, true);
                    }
                  }}
                >
                  {t.copyLogs}
                </button>
              </div>
            </div>
            <pre className="logs-box">
              {filteredLogs.length > 0 ? filteredLogs.join("\n") : t.emptyLogs}
            </pre>
          </section>
        )}
      </main>

      {editingRepo && (
        <div className="modal-backdrop" onClick={() => setEditingRepo(null)}>
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3>{t.repoModalTitle}</h3>
            <p className="repo-path" style={{ marginBottom: 8 }}>
              {editingRepo.path}
            </p>
            <p className="section-desc">{t.repoModalHint}</p>
            <div className="form-grid" style={{ gridTemplateColumns: "1fr" }}>
              <div className="field">
                <label htmlFor="repo-sync">
                  {t.syncIntervalLabel} ({t.minutesUnit})
                </label>
                <input
                  id="repo-sync"
                  type="number"
                  min={1}
                  placeholder={String(editingRepo.effectiveSyncInterval)}
                  value={repoSyncDraft}
                  onChange={(e) => setRepoSyncDraft(e.target.value)}
                />
              </div>
              <div className="field">
                <label htmlFor="repo-debounce">
                  {t.debounceLabel} ({t.minutesUnit})
                </label>
                <input
                  id="repo-debounce"
                  type="number"
                  min={1}
                  placeholder={String(editingRepo.effectiveDebounce)}
                  value={repoDebounceDraft}
                  onChange={(e) => setRepoDebounceDraft(e.target.value)}
                />
              </div>
              <div className="field">
                <label htmlFor="repo-gitexec">{t.gitExecLabel}</label>
                <input
                  id="repo-gitexec"
                  type="text"
                  placeholder={editingRepo.effectiveGitExec}
                  value={repoGitExecDraft}
                  onChange={(e) => setRepoGitExecDraft(e.target.value)}
                />
              </div>
            </div>
            <div className="modal-actions">
              <button type="button" className="btn" onClick={() => setEditingRepo(null)}>
                {t.cancel}
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={busyKey !== ""}
                onClick={() => void handleSaveRepoConfig()}
              >
                {t.save}
              </button>
            </div>
          </div>
        </div>
      )}

      {removingRepo && (
        <div className="modal-backdrop" onClick={() => setRemovingRepo(null)}>
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3>{t.confirmRemoveTitle}</h3>
            <p className="section-desc">{t.confirmRemoveDesc}</p>
            <p className="repo-path" style={{ marginTop: 10 }}>
              {removingRepo.path}
            </p>
            <div className="modal-actions">
              <button type="button" className="btn" onClick={() => setRemovingRepo(null)}>
                {t.cancel}
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={busyKey !== ""}
                onClick={() => {
                  const target = removingRepo.path;
                  setRemovingRepo(null);
                  void runAction(`rm:${target}`, () => api.removeRepo(target), t.repoRemoved);
                }}
              >
                {t.confirm}
              </button>
            </div>
          </div>
        </div>
      )}

      {confirmUninstallOpen && (
        <div className="modal-backdrop" onClick={() => setConfirmUninstallOpen(false)}>
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3>{t.uninstallDaemon}</h3>
            <p className="section-desc">{t.confirmUninstall}</p>
            <div className="modal-actions">
              <button type="button" className="btn" onClick={() => setConfirmUninstallOpen(false)}>
                {t.cancel}
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={busyKey !== ""}
                onClick={() => {
                  setConfirmUninstallOpen(false);
                  void runAction("uninstall", api.uninstallDaemon, t.daemonUninstalled);
                }}
              >
                {t.uninstallDaemon}
              </button>
            </div>
          </div>
        </div>
      )}

      {toast && <div className={`toast ${toast.isError ? "error" : ""}`}>{toast.text}</div>}
    </div>
  );
}
