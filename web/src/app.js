const LIBRARY_PAGE_SIZE = 36;
const LIBRARY_PREFERENCES_KEY = "squeeze.libraryPreferences.v1";
const LIBRARY_CACHE_KEY = "squeeze.libraryCache.v1";
const EMPTY_FILTERS = Object.freeze({
  minSizeMB: "",
  maxSizeMB: "",
  minDurationMinutes: "",
  maxDurationMinutes: "",
  minStorageMBMinute: "",
  maxStorageMBMinute: "",
  minHeight: "",
  codec: "",
  extension: "",
  folder: "",
  modifiedAfter: "",
  modifiedBefore: "",
  includePattern: "",
  excludePattern: "",
  indexStatus: "",
  excludeOutputs: true,
  hideOutputGrew: false,
});

const state = {
  view: "library",
  health: null,
  folder: { path: ".", parent: ".", folders: [] },
  chosenFolder: ".",
  recursive: true,
  videos: [],
  selected: new Set(),
  sort: "opportunity",
  sortDirection: "desc",
  libraryLayout: "grid",
  search: "",
  filters: { ...EMPTY_FILTERS },
  filtersOpen: false,
  savedFilters: [],
  activeSavedFilter: "",
  bulkCount: 25,
  reclaimTargetGB: 10,
  estimate: null,
  estimating: false,
  cleanupMode: "recovery",
  recovery: { count: 0, bytes: 0, pendingReviews: 0 },
  savingCleanupMode: false,
  emptyingRecovery: false,
  libraryVisibleCount: LIBRARY_PAGE_SIZE,
  historyDaysToggled: new Set(),
  scanning: false,
  picking: false,
  settingRoot: false,
  rootInput: "",
  rootDialog: false,
  folderDialog: false,
  recentFolders: [],
  scanStats: null,
  jobs: [],
  settings: {
    crf: 23,
    videoEncoder: "libx264",
    preset: "medium",
    maxHeight: 0,
    audio: "aac",
    audioBitrate: 128,
    container: "mp4",
    postfix: "_squeezed",
    mode: "sequential",
    parallelism: 2,
  },
  compare: null,
};

let comparisonSyncCleanup;
let libraryLoadObserver;
let selectedPlaybackRate = 1;
const HARD_SYNC_DRIFT_SECONDS = 0.05;
const PLAY_SYNC_DRIFT_SECONDS = 0.03;

const icons = {
  library: `<svg viewBox="0 0 24 24"><path d="M4 5.5h6l1.5 2H20v11H4z"/><path d="M4 9h16"/></svg>`,
  encode: `<svg viewBox="0 0 24 24"><path d="m8 8 4-4 4 4M12 4v11"/><path d="M5 14v5h14v-5"/></svg>`,
  queue: `<svg viewBox="0 0 24 24"><path d="M5 6h14M5 12h10M5 18h7"/><circle cx="18" cy="17" r="3"/></svg>`,
  review: `<svg viewBox="0 0 24 24"><path d="M3 7h7v10H3zM14 7h7v10h-7z"/><path d="M10 12h4"/></svg>`,
  folder: `<svg viewBox="0 0 24 24"><path d="M3 6h7l2 2h9v11H3z"/></svg>`,
  grid: `<svg viewBox="0 0 24 24"><path d="M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z"/></svg>`,
  table: `<svg viewBox="0 0 24 24"><path d="M4 5h16v14H4zM4 10h16M4 15h16M9 5v14"/></svg>`,
  play: `<svg viewBox="0 0 24 24"><path d="m9 6 9 6-9 6z"/></svg>`,
  check: `<svg viewBox="0 0 24 24"><path d="m5 12 4 4L19 6"/></svg>`,
  chevron: `<svg viewBox="0 0 24 24"><path d="m9 6 6 6-6 6"/></svg>`,
  spark: `<svg viewBox="0 0 24 24"><path d="m12 3 1.7 5.3L19 10l-5.3 1.7L12 17l-1.7-5.3L5 10l5.3-1.7z"/></svg>`,
};

const app = document.querySelector("#app");

function readLibraryPreferences() {
  try {
    return JSON.parse(localStorage.getItem(LIBRARY_PREFERENCES_KEY) || "null");
  } catch {
    return null;
  }
}

function saveLibraryPreferences() {
  if (!state.health?.root) return;
  try {
    localStorage.setItem(
      LIBRARY_PREFERENCES_KEY,
      JSON.stringify({
        root: state.health.root,
        path: state.chosenFolder,
        recursive: state.recursive,
        layout: state.libraryLayout,
        sort: state.sort,
        sortDirection: state.sortDirection,
        filters: state.filters,
      }),
    );
  } catch {
    // Browsers can disable local storage; the current session still works.
  }
}

function restoreLibraryPreferences(health) {
  if (health.rootSelected) {
    state.chosenFolder = health.scanPath || ".";
    state.recursive = health.recursive ?? true;
  }
  const preferences = readLibraryPreferences();
  if (!preferences) return;
  if (!health.rootSelected) {
    state.rootInput = preferences.root || "";
    return;
  }
  if (preferences.root !== health.root) return;
  state.chosenFolder = preferences.path || ".";
  state.recursive = preferences.recursive ?? true;
  state.libraryLayout = preferences.layout === "table" ? "table" : "grid";
  if (["opportunity", "size", "duration", "resolution", "name"].includes(preferences.sort)) {
    state.sort = preferences.sort;
  }
  state.sortDirection = preferences.sortDirection === "asc" ? "asc" : "desc";
  if (preferences.filters && typeof preferences.filters === "object") {
    state.filters = { ...EMPTY_FILTERS, ...preferences.filters };
  }
}

function restoreLibraryCache(health) {
  try {
    const cached = JSON.parse(sessionStorage.getItem(LIBRARY_CACHE_KEY) || "null");
    if (
      !cached ||
      cached.root !== health.root ||
      cached.path !== state.chosenFolder ||
      cached.recursive !== state.recursive ||
      !Array.isArray(cached.videos)
    ) {
      return false;
    }
    state.videos = cached.videos;
    return true;
  } catch {
    return false;
  }
}

function saveLibraryCache() {
  if (!state.health?.rootSelected) return;
  try {
    sessionStorage.setItem(
      LIBRARY_CACHE_KEY,
      JSON.stringify({
        root: state.health.root,
        path: state.chosenFolder,
        recursive: state.recursive,
        videos: state.videos,
      }),
    );
  } catch {
    // Large libraries or privacy settings can make session storage unavailable.
  }
}

function escapeHTML(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function formatBytes(bytes) {
  if (!Number.isFinite(bytes)) return "—";
  const sign = bytes < 0 ? "-" : "";
  let value = Math.abs(bytes);
  const units = ["B", "KB", "MB", "GB", "TB"];
  let index = 0;
  while (value >= 1000 && index < units.length - 1) {
    value /= 1000;
    index += 1;
  }
  return `${sign}${value.toFixed(index === 0 ? 0 : value >= 100 ? 0 : 1)} ${units[index]}`;
}

function formatDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return "—";
  const hours = Math.floor(seconds / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  const rest = Math.round(seconds % 60);
  return hours
    ? `${hours}:${String(minutes).padStart(2, "0")}:${String(rest).padStart(2, "0")}`
    : `${minutes}:${String(rest).padStart(2, "0")}`;
}

function formatPercent(value) {
  return `${Math.abs(value || 0).toFixed(1)}%`;
}

function storagePerMinute(bytesPerSecond) {
  return formatBytes(Math.max(0, bytesPerSecond || 0) * 60);
}

function storageIntensity(bytesPerSecond) {
  const megabytesPerMinute = ((bytesPerSecond || 0) * 60) / 1_000_000;
  if (megabytesPerMinute >= 150) {
    return { label: "Very heavy", tone: "very-heavy" };
  }
  if (megabytesPerMinute >= 50) {
    return { label: "Heavy", tone: "heavy" };
  }
  if (megabytesPerMinute >= 15) {
    return { label: "Moderate", tone: "moderate" };
  }
  return { label: "Light", tone: "light" };
}

function mediaURL(path) {
  return `/api/media?path=${encodeURIComponent(path)}`;
}

function thumbnailURL(path) {
  return `/api/thumbnail?path=${encodeURIComponent(path)}`;
}

async function api(path, options = {}) {
  const response = await fetch(path, {
    ...options,
    headers: {
      ...(options.body ? { "Content-Type": "application/json" } : {}),
      ...options.headers,
    },
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || `Request failed (${response.status})`);
  return data;
}

function toast(message, tone = "good") {
  const item = document.createElement("div");
  item.className = `toast ${tone}`;
  item.innerHTML = `<span>${tone === "good" ? icons.check : "!"}</span>${escapeHTML(message)}`;
  document.querySelector("#toast-region").append(item);
  setTimeout(() => item.remove(), 4500);
}

function selectedBytes() {
  return state.videos
    .filter((video) => state.selected.has(video.path))
    .reduce((total, video) => total + video.size, 0);
}

function selectedDuration() {
  return state.videos
    .filter((video) => state.selected.has(video.path))
    .reduce((total, video) => total + video.duration, 0);
}

function pendingReviewTasks() {
  return state.jobs.flatMap((job) =>
    job.tasks
      .filter((task) => task.state === "completed" && !task.reviewDecision)
      .map((task) => ({ ...task, jobId: job.id, jobCreatedAt: job.createdAt })),
  );
}

function reviewHistoryTasks() {
  return state.jobs
    .flatMap((job) =>
      job.tasks
        .filter((task) => task.reviewDecision)
        .map((task) => ({ ...task, jobId: job.id, jobCreatedAt: job.createdAt })),
    )
    .sort(
      (a, b) =>
        new Date(b.reviewedAt || b.jobCreatedAt).getTime() -
        new Date(a.reviewedAt || a.jobCreatedAt).getTime(),
    );
}

function activeJobs() {
  return state.jobs.filter((job) => job.status === "queued" || job.status === "running");
}

function rootChangeLocked() {
  return state.jobs.some((job) => ["queued", "running", "paused"].includes(job.status));
}

function queueJobs() {
  return state.jobs.filter(
    (job) =>
      job.status === "queued" ||
      job.status === "running" ||
      job.status === "paused" ||
      job.status === "interrupted" ||
      job.status === "cancelled" ||
      job.tasks.some((task) => task.state === "failed"),
  );
}

function shell(content) {
  const reviews = pendingReviewTasks().length;
  const running = activeJobs().length;
  return `
    <div class="shell">
      <aside class="sidebar">
        <button class="brand" data-view="library" aria-label="Squeeze home">
          <span class="brand-mark"><i></i><i></i><i></i></span>
          <span>SQUEEZE</span>
        </button>
        <nav aria-label="Primary navigation">
          ${navItem("library", "Library", icons.library)}
          ${navItem("encode", "Encode", icons.encode, state.selected.size || "")}
          ${navItem("queue", "Queue", icons.queue, running || "")}
          ${navItem("review", "Review", icons.review, reviews || "")}
        </nav>
        <div class="sidebar-foot">
          <span class="status-dot"></span>
          <div>
            <strong>Local engine</strong>
            <small>${escapeHTML(
              state.health?.rootSelected
                ? "FFmpeg ready"
                : state.health?.ffmpeg
                  ? "Choose a folder"
                  : "Connecting…",
            )}</small>
          </div>
        </div>
      </aside>
      <main>
        ${content}
      </main>
      ${state.folderDialog ? folderDialog() : ""}
      ${state.rootDialog ? rootPathDialog() : ""}
      ${state.compare ? compareDialog() : ""}
    </div>
  `;
}

function navItem(view, label, icon, badge = "") {
  return `
    <button class="nav-item ${state.view === view ? "active" : ""}" data-view="${view}">
      ${icon}<span>${label}</span>${badge ? `<em>${badge}</em>` : ""}
    </button>
  `;
}

function pageHeader(eyebrow, title, copy, action = "") {
  return `
    <header class="page-header">
      <div>
        <p class="eyebrow">${eyebrow}</p>
        <h1>${title}</h1>
        <p class="lede">${copy}</p>
      </div>
      ${action}
    </header>
  `;
}

function render() {
  if (comparisonSyncCleanup) {
    comparisonSyncCleanup();
    comparisonSyncCleanup = null;
  }
  if (libraryLoadObserver) {
    libraryLoadObserver.disconnect();
    libraryLoadObserver = null;
  }
  const content =
    state.view === "library"
      ? libraryView()
      : state.view === "encode"
        ? encodeView()
        : state.view === "queue"
          ? queueView()
          : reviewView();
  // Polling re-renders the page; keep the history panel where the user left it.
  const historyScroll = document.querySelector(".history-scroll")?.scrollTop ?? 0;
  app.innerHTML = shell(content);
  renderedJobsKey = jobsLayoutKey();
  const historyPanel = document.querySelector(".history-scroll");
  if (historyPanel) historyPanel.scrollTop = historyScroll;
  if (state.view === "library") {
    requestAnimationFrame(setupLibraryInfiniteScroll);
  }
}

function optionalNumber(value) {
  const parsed = Number(value);
  return value === "" || !Number.isFinite(parsed) ? null : parsed;
}

function matchesPattern(value, pattern) {
  const trimmed = String(pattern || "").trim();
  if (!trimmed) return true;
  const escaped = trimmed
    .replace(/[.+?^${}()|[\]\\]/g, "\\$&")
    .replaceAll("*", ".*");
  try {
    return new RegExp(escaped, "i").test(value);
  } catch {
    return value.toLowerCase().includes(trimmed.toLowerCase());
  }
}

function filteredVideos() {
  const term = state.search.trim().toLowerCase();
  const filters = state.filters;
  const minSize = optionalNumber(filters.minSizeMB);
  const maxSize = optionalNumber(filters.maxSizeMB);
  const minDuration = optionalNumber(filters.minDurationMinutes);
  const maxDuration = optionalNumber(filters.maxDurationMinutes);
  const minStorage = optionalNumber(filters.minStorageMBMinute);
  const maxStorage = optionalNumber(filters.maxStorageMBMinute);
  const minHeight = optionalNumber(filters.minHeight);
  const modifiedAfter = filters.modifiedAfter ? new Date(`${filters.modifiedAfter}T00:00:00`).getTime() : null;
  const modifiedBefore = filters.modifiedBefore ? new Date(`${filters.modifiedBefore}T23:59:59.999`).getTime() : null;
  return state.videos.filter((video) => {
    const sizeMB = video.size / 1_000_000;
    const durationMinutes = video.duration / 60;
    const storageMBMinute = (video.bytesPerSecond * 60) / 1_000_000;
    const modified = new Date(video.modifiedAt).getTime();
    const extension = video.name.includes(".")
      ? `.${video.name.split(".").pop().toLowerCase()}`
      : "";
    const filenameStem = extension ? video.name.slice(0, -extension.length) : video.name;
    if (
      term &&
      !video.name.toLowerCase().includes(term) &&
      !video.directory.toLowerCase().includes(term)
    ) {
      return false;
    }
    if (minSize !== null && sizeMB < minSize) return false;
    if (maxSize !== null && sizeMB > maxSize) return false;
    if (minDuration !== null && durationMinutes < minDuration) return false;
    if (maxDuration !== null && durationMinutes > maxDuration) return false;
    if (minStorage !== null && storageMBMinute < minStorage) return false;
    if (maxStorage !== null && storageMBMinute > maxStorage) return false;
    if (minHeight !== null && video.height < minHeight) return false;
    if (filters.codec && video.codec !== filters.codec) return false;
    if (filters.extension && extension !== filters.extension) return false;
    if (filters.folder && video.directory !== filters.folder) return false;
    if (modifiedAfter !== null && modified < modifiedAfter) return false;
    if (modifiedBefore !== null && modified > modifiedBefore) return false;
    if (!matchesPattern(video.name, filters.includePattern)) return false;
    if (filters.excludePattern && matchesPattern(video.name, filters.excludePattern)) return false;
    if (filters.indexStatus && video.indexStatus !== filters.indexStatus) return false;
    if (filters.hideOutputGrew && video.outputGrewAt) return false;
    if (filters.excludeOutputs && state.settings.postfix && filenameStem.endsWith(state.settings.postfix)) {
      return false;
    }
    return true;
  });
}

function sortedVideos() {
  const list = filteredVideos();
  const selectors = {
    opportunity: (video) => video.bytesPerSecond,
    size: (video) => video.size,
    duration: (video) => video.duration,
    resolution: (video) => video.width * video.height,
    name: (video) => video.name.toLowerCase(),
  };
  const selector = selectors[state.sort];
  return [...list].sort((a, b) => {
    const av = selector(a);
    const bv = selector(b);
    const comparison = typeof av === "string" ? av.localeCompare(bv) : av - bv;
    return state.sortDirection === "asc" ? comparison : -comparison;
  });
}

function libraryView() {
  const videos = sortedVideos();
  const visibleVideos = videos.slice(0, state.libraryVisibleCount);
  const rootLocked = rootChangeLocked();
  const action = `
    <button class="button primary" data-action="open-root-dialog" ${rootLocked ? "disabled" : ""} title="${rootLocked ? "Restart Squeeze to choose a different media root after creating jobs" : ""}">
      ${icons.folder}<span>${rootLocked ? "Folder locked for this session" : state.health?.rootSelected ? "Change media path" : "Set media path"}</span>
    </button>`;
  return `
    <section class="page">
      ${pageHeader(
        "Local media library",
        "Find the heavy hitters.",
        "Storage per minute is file size divided by runtime. Higher values surface space-heavy videos worth reviewing—not a promised savings percentage.",
        action,
      )}
      ${state.health?.rootSelected ? folderRibbon() : rootChooser()}
      ${state.health?.rootSelected ? libraryToolbar(videos) : ""}
      ${state.health?.rootSelected && state.filtersOpen ? advancedFilters() : ""}
      ${
        state.scanning
          ? scanSkeleton()
          : !state.health?.rootSelected
            ? ""
          : videos.length
            ? `
              ${libraryItems(visibleVideos)}
              ${libraryLoadMore(visibleVideos.length, videos.length)}`
            : emptyLibrary()
      }
      ${state.selected.size ? selectionDock() : ""}
    </section>
  `;
}

function folderRibbon() {
  return `
    <section class="folder-ribbon">
      <div class="folder-icon">${icons.folder}</div>
      <div>
        <span>Scanning from</span>
        <strong>${escapeHTML(state.chosenFolder === "." ? state.health?.rootName || "Media root" : state.chosenFolder)}</strong>
        ${state.scanStats ? `<small>${state.scanStats.reused.toLocaleString()} indexed · ${state.scanStats.probed.toLocaleString()} probed</small>` : ""}
      </div>
      ${recentFolderPicker()}
      <label class="toggle-row">
        <input type="checkbox" id="recursive" ${state.recursive ? "checked" : ""} />
        <span class="toggle"></span>
        Include nested folders
      </label>
      <button class="button quiet" data-action="open-folder">Browse inside</button>
      <button class="button quiet" data-action="scan" ${state.scanning ? "disabled" : ""}>
        ${state.scanning ? `<span class="spinner"></span> Scanning…` : "Rescan"}
      </button>
    </section>
  `;
}

function recentFolderPicker() {
  if (!state.recentFolders.length) return "";
  return `
    <label class="recent-folder-picker">
      <span>Recent folder</span>
      <select id="recentFolder" ${rootChangeLocked() ? "disabled" : ""}>
        ${state.recentFolders
          .map(
            (folder) => `
              <option value="${escapeHTML(folder.path)}" ${folder.active ? "selected" : ""} ${folder.status === "missing" ? "disabled" : ""}>
                ${escapeHTML(folder.name)} · ${folder.videoCount.toLocaleString()} videos · ${formatBytes(folder.totalBytes)}${folder.status === "missing" ? " · missing" : ""}
              </option>`,
          )
          .join("")}
      </select>
    </label>
  `;
}

function rootChooser() {
  return `
    <div class="root-chooser">
      <div class="empty-orbit">${icons.folder}<i></i></div>
      <p class="eyebrow">No media folder selected</p>
      <h2>Tell Squeeze where your videos live.</h2>
      <p>Paste an absolute Linux or Windows path. Under WSL, paths such as <code>C:\\Users\\you\\Videos</code> are translated automatically.</p>
      ${recentFolderPicker()}
      ${rootPathEntry("root-path")}
      <div class="root-divider"><span>or</span></div>
      <button class="button quiet" data-action="pick-root" ${state.picking ? "disabled" : ""}>
        ${icons.folder} ${state.picking ? "Folder browser is open…" : "Use system folder browser"}
      </button>
    </div>
  `;
}

function rootPathEntry(id) {
  return `
    <div class="path-entry">
      <label for="${id}">Media folder path</label>
      <div>
        <input id="${id}" data-root-input value="${escapeHTML(state.rootInput)}" placeholder="/mnt/c/Users/you/Videos" autocomplete="off" spellcheck="false" />
        <button class="button primary" data-action="set-root" ${state.settingRoot ? "disabled" : ""}>
          ${state.settingRoot ? `<span class="spinner"></span> Checking…` : `Open folder ${icons.chevron}`}
        </button>
      </div>
      <small>Examples: <code>/home/you/Videos</code>, <code>/mnt/d/Media</code>, or <code>D:\\Media</code></small>
    </div>
  `;
}

function activeFilterCount() {
  return Object.keys(EMPTY_FILTERS).filter(
    (key) => String(state.filters[key]) !== String(EMPTY_FILTERS[key]),
  ).length;
}

function libraryToolbar(videos) {
  const allSelected = videos.length && videos.every((video) => state.selected.has(video.path));
  const filterCount = activeFilterCount();
  return `
    <div class="library-toolbar">
      <label class="check-row">
        <input type="checkbox" data-action="select-all" ${allSelected ? "checked" : ""} />
        <span></span>
        ${videos.length} matching video${videos.length === 1 ? "" : "s"}
      </label>
      <div class="toolbar-right">
        <label class="search-box">
          <svg viewBox="0 0 24 24"><circle cx="11" cy="11" r="6"/><path d="m16 16 4 4"/></svg>
          <input id="search" value="${escapeHTML(state.search)}" placeholder="Filter videos" />
        </label>
        <label class="select-box">
          <span>Sort</span>
          <select id="sort">
            <option value="opportunity" ${state.sort === "opportunity" ? "selected" : ""}>Storage per minute · ${state.sort === "opportunity" && state.sortDirection === "asc" ? "lowest" : "highest"}</option>
            <option value="size" ${state.sort === "size" ? "selected" : ""}>${state.sort === "size" && state.sortDirection === "asc" ? "Smallest" : "Largest"} size</option>
            <option value="duration" ${state.sort === "duration" ? "selected" : ""}>${state.sort === "duration" && state.sortDirection === "asc" ? "Shortest" : "Longest"} duration</option>
            <option value="name" ${state.sort === "name" ? "selected" : ""}>Name ${state.sort === "name" && state.sortDirection === "desc" ? "Z–A" : "A–Z"}</option>
          </select>
        </label>
        <button class="filter-toggle ${state.filtersOpen ? "active" : ""}" data-action="toggle-filters">
          Filters${filterCount ? `<em>${filterCount}</em>` : ""}
        </button>
        <div class="layout-switch" aria-label="Library layout">
          <button data-action="set-layout" data-layout="grid" class="${state.libraryLayout === "grid" ? "active" : ""}" aria-label="Grid view" title="Grid view">${icons.grid}</button>
          <button data-action="set-layout" data-layout="table" class="${state.libraryLayout === "table" ? "active" : ""}" aria-label="Table view" title="Table view">${icons.table}</button>
        </div>
      </div>
    </div>
  `;
}

function uniqueVideoValues(selector) {
  return [...new Set(state.videos.map(selector).filter(Boolean))].sort((a, b) =>
    String(a).localeCompare(String(b)),
  );
}

function filterInput(key, label, suffix = "", type = "number") {
  return `
    <label>
      <span>${label}</span>
      <div class="${suffix ? "input-suffix" : ""}">
        <input data-filter="${key}" type="${type}" value="${escapeHTML(state.filters[key])}" ${type === "number" ? 'min="0" step="any"' : ""} />
        ${suffix ? `<i>${suffix}</i>` : ""}
      </div>
    </label>
  `;
}

function filterSelect(key, label, options) {
  return `
    <label>
      <span>${label}</span>
      <select data-filter="${key}">
        <option value="">Any</option>
        ${options
          .map(
            ([value, title]) =>
              `<option value="${escapeHTML(value)}" ${String(state.filters[key]) === String(value) ? "selected" : ""}>${escapeHTML(title)}</option>`,
          )
          .join("")}
      </select>
    </label>
  `;
}

function advancedFilters() {
  const codecs = uniqueVideoValues((video) => video.codec).map((value) => [value, value.toUpperCase()]);
  const extensions = uniqueVideoValues((video) => {
    const index = video.name.lastIndexOf(".");
    return index >= 0 ? video.name.slice(index).toLowerCase() : "";
  }).map((value) => [value, value]);
  const folders = uniqueVideoValues((video) => video.directory).map((value) => [
    value,
    value === "." ? "Root folder" : value,
  ]);
  return `
    <section class="filter-panel">
      <header>
        <div><p class="eyebrow">Full-library query</p><h2>Narrow the batch</h2></div>
        <button class="text-button" data-action="clear-filters">Reset filters</button>
      </header>
      <div class="filter-grid">
        ${filterInput("minSizeMB", "Minimum size", "MB")}
        ${filterInput("maxSizeMB", "Maximum size", "MB")}
        ${filterInput("minDurationMinutes", "Minimum duration", "min")}
        ${filterInput("maxDurationMinutes", "Maximum duration", "min")}
        ${filterInput("minStorageMBMinute", "Minimum storage rate", "MB/min")}
        ${filterInput("maxStorageMBMinute", "Maximum storage rate", "MB/min")}
        ${filterSelect("minHeight", "Minimum resolution", [
          ["720", "720p"],
          ["1080", "1080p"],
          ["1440", "1440p"],
          ["2160", "2160p / 4K"],
        ])}
        ${filterSelect("codec", "Codec", codecs)}
        ${filterSelect("extension", "Container", extensions)}
        ${filterSelect("folder", "Folder", folders)}
        ${filterInput("modifiedAfter", "Modified after", "", "date")}
        ${filterInput("modifiedBefore", "Modified before", "", "date")}
        ${filterInput("includePattern", "Filename includes", "", "text")}
        ${filterInput("excludePattern", "Filename excludes", "", "text")}
        ${filterSelect("indexStatus", "Latest scan", [
          ["new", "New"],
          ["changed", "Changed"],
          ["unchanged", "Unchanged"],
        ])}
        <label class="filter-check">
          <input type="checkbox" data-filter="excludeOutputs" ${state.filters.excludeOutputs ? "checked" : ""} />
          <span>Hide files ending in ${escapeHTML(state.settings.postfix || "the output postfix")}</span>
        </label>
        <label class="filter-check">
          <input type="checkbox" data-filter="hideOutputGrew" ${state.filters.hideOutputGrew ? "checked" : ""} />
          <span>Hide files that grew when compressed</span>
        </label>
      </div>
      <div class="filter-presets">
        <label>
          <span>Saved filter</span>
          <select id="savedFilter">
            <option value="">Choose a preset…</option>
            ${state.savedFilters
              .map(
                (item) =>
                  `<option value="${item.id}" ${String(item.id) === String(state.activeSavedFilter) ? "selected" : ""}>${escapeHTML(item.name)}</option>`,
              )
              .join("")}
          </select>
        </label>
        <button class="button quiet" data-action="apply-saved-filter" ${state.activeSavedFilter ? "" : "disabled"}>Apply</button>
        <button class="button quiet" data-action="delete-saved-filter" ${state.activeSavedFilter ? "" : "disabled"}>Delete</button>
        <label class="preset-name"><span>Preset name</span><input id="filterPresetName" maxlength="80" placeholder="Large archival files" /></label>
        <button class="button primary" data-action="save-filter">Save current</button>
      </div>
      <div class="bulk-tools">
        <div><strong>Bulk selection</strong><small>Actions use all matching videos, including rows not rendered yet.</small></div>
        <label><span>Top</span><input id="bulkCount" type="number" min="1" max="10000" value="${state.bulkCount}" /></label>
        <button class="button quiet" data-action="select-top">Select top</button>
        <label><span>Source target</span><div class="input-suffix"><input id="reclaimTarget" type="number" min="0.1" step="0.1" value="${state.reclaimTargetGB}" /><i>GB</i></div></label>
        <button class="button quiet" data-action="select-target">Select to target</button>
        <button class="button quiet" data-action="invert-selection">Invert matching</button>
        <button class="text-button" data-action="clear-selection">Clear selection</button>
      </div>
    </section>
  `;
}

function libraryItems(videos) {
  if (state.libraryLayout === "table") {
    return `
      <div class="video-table-wrap">
        <table class="video-table">
          <thead>
            <tr>
              <th class="select-column"><span class="visually-hidden">Select</span></th>
              ${tableSortHeader("name", "Video")}
              ${tableSortHeader("size", "Size")}
              ${tableSortHeader("opportunity", "Storage / min")}
              ${tableSortHeader("duration", "Length")}
              ${tableSortHeader("resolution", "Resolution")}
              <th>Codec</th>
            </tr>
          </thead>
          <tbody data-library-items data-rendered-count="${videos.length}">
            ${videos.map(videoTableRow).join("")}
          </tbody>
        </table>
      </div>
    `;
  }
  return `
    <div class="video-grid" data-library-items data-rendered-count="${videos.length}">
      ${videos.map(videoCard).join("")}
    </div>
  `;
}

function tableSortHeader(field, label) {
  const active = state.sort === field;
  const direction = active ? state.sortDirection : "none";
  const ariaSort = active ? (direction === "asc" ? "ascending" : "descending") : "none";
  return `
    <th aria-sort="${ariaSort}">
      <button data-action="sort-library" data-sort="${field}" class="${active ? "active" : ""}">
        ${label}<span>${active ? (direction === "asc" ? "↑" : "↓") : "↕"}</span>
      </button>
    </th>
  `;
}

function videoCard(video, index) {
  const checked = state.selected.has(video.path);
  const intensity = storageIntensity(video.bytesPerSecond);
  const perMinute = storagePerMinute(video.bytesPerSecond);
  return `
    <article class="video-card ${checked ? "selected" : ""}" style="--delay:${Math.min(index, 10) * 35}ms">
      <button class="poster" data-action="preview" data-path="${escapeHTML(video.path)}" aria-label="Preview ${escapeHTML(video.name)}">
        <img src="${thumbnailURL(video.path)}" alt="" loading="lazy" />
        <span class="play">${icons.play}</span>
        <span class="duration">${formatDuration(video.duration)}</span>
        <span class="codec">${escapeHTML(video.codec || "video")}</span>
        ${grewBadge(video)}
      </button>
      <div class="card-body" data-action="toggle-video" data-path="${escapeHTML(video.path)}">
        <label class="card-check check-row">
          <input type="checkbox" data-action="select-video" data-path="${escapeHTML(video.path)}" ${checked ? "checked" : ""} />
          <span></span>
        </label>
        <div class="card-copy">
          <h3 title="${escapeHTML(video.name)}">${escapeHTML(video.name)}</h3>
          <p>${escapeHTML(video.directory === "." ? "Root folder" : video.directory)}</p>
        </div>
        <dl class="metrics">
          <div><dt>Size</dt><dd>${formatBytes(video.size)}</dd></div>
          <div><dt>Length</dt><dd>${formatDuration(video.duration)}</dd></div>
          <div><dt>Frame</dt><dd>${video.width}×${video.height}</dd></div>
        </dl>
        <div class="storage-ratio" title="File size divided by playback duration. A higher number means every minute occupies more storage, but it is not a guaranteed compression saving.">
          <div>
            <span>Size ÷ duration</span>
            <strong>${perMinute}<small>/ min</small></strong>
          </div>
          <em class="${intensity.tone}">${intensity.label}<small> storage rate</small></em>
        </div>
      </div>
    </article>
  `;
}

function grewBadge(video) {
  if (!video.outputGrewAt) return "";
  const when = new Date(video.outputGrewAt).toLocaleDateString();
  return `<span class="grew-badge" title="${escapeHTML(`${video.outputGrewNote} (${when})`)}">Grew last time</span>`;
}

function videoTableRow(video) {
  const checked = state.selected.has(video.path);
  const intensity = storageIntensity(video.bytesPerSecond);
  return `
    <tr class="video-table-row ${checked ? "selected" : ""}" data-action="toggle-video" data-path="${escapeHTML(video.path)}">
      <td class="select-column">
        <label class="table-check check-row" aria-label="Select ${escapeHTML(video.name)}">
          <input type="checkbox" data-action="select-video" data-path="${escapeHTML(video.path)}" ${checked ? "checked" : ""} />
          <span></span>
        </label>
      </td>
      <td>
        <button class="table-video-cell" data-action="preview" data-path="${escapeHTML(video.path)}" title="Preview ${escapeHTML(video.name)}">
          <img src="${thumbnailURL(video.path)}" alt="" loading="lazy" />
          <span>
            <strong>${escapeHTML(video.name)}</strong>
            <small>${escapeHTML(video.directory === "." ? "Root folder" : video.directory)}</small>
          </span>
          ${grewBadge(video)}
        </button>
      </td>
      <td class="numeric"><strong>${formatBytes(video.size)}</strong></td>
      <td class="numeric ratio-cell">
        <strong>${storagePerMinute(video.bytesPerSecond)}/min</strong>
        <small class="${intensity.tone}">${intensity.label}</small>
      </td>
      <td class="numeric">${formatDuration(video.duration)}</td>
      <td class="numeric">${video.width}×${video.height}</td>
      <td><span class="table-codec">${escapeHTML(video.codec || "video")}</span></td>
    </tr>
  `;
}

function selectionDock() {
  return `
    <div class="selection-dock">
      <div class="selection-count"><strong>${state.selected.size}</strong><span>selected</span></div>
      <div class="dock-divider"></div>
      <div class="selection-stat"><small>Source size</small><strong>${formatBytes(selectedBytes())}</strong></div>
      <div class="selection-stat"><small>Total runtime</small><strong>${formatDuration(selectedDuration())}</strong></div>
      <button class="button primary" data-view="encode">
        Configure compression ${icons.chevron}
      </button>
    </div>
  `;
}

function updateSelectionUI() {
  document.querySelectorAll('[data-action="select-video"]').forEach((input) => {
    const selected = state.selected.has(input.dataset.path);
    input.checked = selected;
    input.closest(".video-card, .video-table-row")?.classList.toggle("selected", selected);
  });

  const visible = sortedVideos();
  const selectAll = document.querySelector('[data-action="select-all"]');
  if (selectAll) {
    const selectedVisible = visible.filter((video) => state.selected.has(video.path)).length;
    selectAll.checked = visible.length > 0 && selectedVisible === visible.length;
    selectAll.indeterminate = selectedVisible > 0 && selectedVisible < visible.length;
  }

  const existingDock = document.querySelector(".selection-dock");
  if (state.selected.size) {
    if (existingDock) {
      existingDock.outerHTML = selectionDock();
    } else {
      document.querySelector("main .page")?.insertAdjacentHTML("beforeend", selectionDock());
    }
  } else {
    existingDock?.remove();
  }

  const encodeNav = document.querySelector('.nav-item[data-view="encode"]');
  const badge = encodeNav?.querySelector("em");
  if (state.selected.size) {
    if (badge) badge.textContent = state.selected.size;
    else encodeNav?.insertAdjacentHTML("beforeend", `<em>${state.selected.size}</em>`);
  } else {
    badge?.remove();
  }
}

function emptyLibrary() {
  return `
    <div class="empty-state">
      <div class="empty-orbit">${icons.folder}<i></i></div>
      <p class="eyebrow">Ready when you are</p>
      <h2>No videos found in this folder.</h2>
      <p>Nothing is uploaded. Squeeze reads and writes directly on this machine.</p>
      <button class="button primary" data-action="open-folder">${icons.folder} Browse inside media root</button>
    </div>
  `;
}

function scanSkeleton() {
  return `<div class="video-grid">${Array.from({ length: 6 }, () => `<div class="skeleton-card"><i></i><span></span><span></span></div>`).join("")}</div>`;
}

function libraryLoadMore(shown, total) {
  if (shown >= total) return "";
  return `
    <div class="library-load-more" data-library-sentinel>
      <small>Showing ${shown.toLocaleString()} of ${total.toLocaleString()} videos</small>
      <button class="button quiet" data-action="load-more-videos">Load ${Math.min(LIBRARY_PAGE_SIZE, total - shown)} more</button>
    </div>
  `;
}

function setupLibraryInfiniteScroll() {
  const sentinel = document.querySelector("[data-library-sentinel]");
  if (!sentinel || !("IntersectionObserver" in window)) return;
  libraryLoadObserver = new IntersectionObserver(
    (entries) => {
      if (entries.some((entry) => entry.isIntersecting)) loadMoreLibraryVideos();
    },
    { rootMargin: "600px 0px" },
  );
  libraryLoadObserver.observe(sentinel);
}

function loadMoreLibraryVideos() {
  const container = document.querySelector("[data-library-items][data-rendered-count]");
  const sentinel = document.querySelector("[data-library-sentinel]");
  if (!container || !sentinel) return;

  const videos = sortedVideos();
  const start = Number(container.dataset.renderedCount || 0);
  if (start >= videos.length) {
    sentinel.remove();
    libraryLoadObserver?.disconnect();
    libraryLoadObserver = null;
    return;
  }

  const end = Math.min(start + LIBRARY_PAGE_SIZE, videos.length);
  const renderer = state.libraryLayout === "table" ? videoTableRow : videoCard;
  container.insertAdjacentHTML(
    "beforeend",
    videos
      .slice(start, end)
      .map((video, index) => renderer(video, start + index))
      .join(""),
  );
  container.dataset.renderedCount = String(end);
  state.libraryVisibleCount = end;

  if (end >= videos.length) {
    sentinel.remove();
    libraryLoadObserver?.disconnect();
    libraryLoadObserver = null;
  } else {
    sentinel.querySelector("small").textContent =
      `Showing ${end.toLocaleString()} of ${videos.length.toLocaleString()} videos`;
    sentinel.querySelector("button").textContent =
      `Load ${Math.min(LIBRARY_PAGE_SIZE, videos.length - end)} more`;
  }
}

function folderDialog() {
  const parts = state.folder.path === "." ? [] : state.folder.path.split("/");
  return `
    <div class="modal-backdrop" data-action="close-folder">
      <section class="modal folder-modal" role="dialog" aria-modal="true" aria-labelledby="folder-title">
        <button class="modal-close" data-action="close-folder" aria-label="Close">×</button>
        <p class="eyebrow">Media root</p>
        <h2 id="folder-title">Choose a folder</h2>
        <p class="modal-copy">Squeeze can only see folders beneath <strong>${escapeHTML(state.health?.root || "the configured root")}</strong>.</p>
        <div class="breadcrumbs">
          <button data-folder=".">${escapeHTML(state.health?.rootName || "Root")}</button>
          ${parts
            .map((part, index) => {
              const path = parts.slice(0, index + 1).join("/");
              return `<span>/</span><button data-folder="${escapeHTML(path)}">${escapeHTML(part)}</button>`;
            })
            .join("")}
        </div>
        <div class="folder-list">
          ${
            state.folder.path !== "."
              ? `<button class="folder-row parent" data-folder="${escapeHTML(state.folder.parent)}"><span>${icons.folder}</span><div><strong>Go up</strong><small>${escapeHTML(state.folder.parent)}</small></div>${icons.chevron}</button>`
              : ""
          }
          ${
            state.folder.folders.length
              ? state.folder.folders
                  .map(
                    (folder) => `
                    <button class="folder-row" data-folder="${escapeHTML(folder.path)}">
                      <span>${icons.folder}</span><div><strong>${escapeHTML(folder.name)}</strong><small>${escapeHTML(folder.path)}</small></div>${icons.chevron}
                    </button>`,
                  )
                  .join("")
              : `<div class="folder-empty">No subfolders here. You can still choose this folder.</div>`
          }
        </div>
        <footer class="modal-actions">
          <button class="button quiet" data-action="close-folder">Cancel</button>
          <button class="button primary" data-action="choose-current">Choose this folder</button>
        </footer>
      </section>
    </div>
  `;
}

function rootPathDialog() {
  return `
    <div class="modal-backdrop" data-action="close-root-dialog">
      <section class="modal root-modal" role="dialog" aria-modal="true" aria-labelledby="root-title">
        <button class="modal-close" data-action="close-root-dialog" aria-label="Close">×</button>
        <p class="eyebrow">Local media access</p>
        <h2 id="root-title">Set the media folder path</h2>
        <p class="modal-copy">Squeeze will only expose this directory and its nested folders to the web interface.</p>
        ${rootPathEntry("root-path-dialog")}
        <div class="root-divider"><span>optional</span></div>
        <button class="button quiet wide" data-action="pick-root">${icons.folder} Use system folder browser</button>
      </section>
    </div>
  `;
}

function encodeView() {
  const count = state.selected.size;
  const encoder = selectedEncoder();
  return `
    <section class="page">
      ${pageHeader(
        "Compression recipe",
        "Shape the output.",
        "CRF controls quality; preset controls encoding time. Start balanced, then review before removing anything.",
      )}
      <div class="encode-layout">
        <section class="settings-panel">
          <div class="panel-heading"><div><p class="eyebrow">Video encoder</p><h2>Choose the compression engine</h2></div><span class="engine-pill">${escapeHTML(encoder.label)}</span></div>
          ${encoderPicker()}
          <div class="preset-strip">
            ${recipeButton("smaller", "Smaller", "CRF 28 · slow", 28, "slow")}
            ${recipeButton("balanced", "Balanced", "CRF 23 · medium", 23, "medium")}
            ${recipeButton("quality", "High quality", "CRF 19 · slow", 19, "slow")}
          </div>
          <div class="setting-grid">
            <label class="setting">
              <span><strong>${encoder.hardware ? "Quality level" : "Constant quality"}</strong><small>Lower is higher quality and larger</small></span>
              <output id="crf-output">${state.settings.crf}</output>
              <input type="range" id="crf" min="16" max="32" value="${state.settings.crf}" />
              <div class="range-labels"><span>Higher quality</span><span>Smaller file</span></div>
            </label>
            <label class="setting">
              <span><strong>Speed preset</strong><small>Slower usually compresses more efficiently</small></span>
              <select id="preset">
                ${["veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow"]
                  .map((value) => `<option ${state.settings.preset === value ? "selected" : ""}>${value}</option>`)
                  .join("")}
              </select>
            </label>
            <label class="setting">
              <span><strong>Maximum height</strong><small>Only downscales larger sources</small></span>
              <select id="maxHeight">
                ${[
                  [0, "Keep original"],
                  [2160, "2160p · 4K"],
                  [1440, "1440p"],
                  [1080, "1080p"],
                  [720, "720p"],
                  [480, "480p"],
                ]
                  .map(([value, label]) => `<option value="${value}" ${state.settings.maxHeight === value ? "selected" : ""}>${label}</option>`)
                  .join("")}
              </select>
            </label>
          </div>
          <div class="panel-heading divided"><div><p class="eyebrow">Output</p><h2>Audio & files</h2></div></div>
          <div class="form-grid">
            ${selectField("audio", "Audio", [["aac", "AAC encode"], ["copy", "Copy source"], ["none", "Remove audio"]])}
            <label><span>AAC bitrate</span><div class="input-suffix"><input id="audioBitrate" type="number" min="48" max="512" value="${state.settings.audioBitrate}" /><i>kbps</i></div></label>
            ${selectField("container", "Container", [["mp4", "MP4"], ["mkv", "Matroska (MKV)"]])}
            <label><span>Filename postfix</span><input id="postfix" value="${escapeHTML(state.settings.postfix)}" /></label>
          </div>
        </section>
        <aside class="run-panel">
          <p class="eyebrow">Run summary</p>
          <div class="big-number">${count}</div>
          <h2>video${count === 1 ? "" : "s"} queued</h2>
          <p>${formatBytes(selectedBytes())} of source media</p>
          <div class="run-rule"></div>
          ${estimatePanel()}
          <fieldset>
            <legend>Execution</legend>
            <label class="radio-card ${state.settings.mode === "sequential" ? "active" : ""}">
              <input type="radio" name="mode" value="sequential" ${state.settings.mode === "sequential" ? "checked" : ""}/>
              <span><strong>Sequential</strong><small>One at a time · gentler on the system</small></span>
            </label>
            <label class="radio-card ${state.settings.mode === "parallel" ? "active" : ""}">
              <input type="radio" name="mode" value="parallel" ${state.settings.mode === "parallel" ? "checked" : ""}/>
              <span><strong>Parallel</strong><small>Faster throughput · higher CPU use</small></span>
            </label>
          </fieldset>
          <label class="parallel-count ${state.settings.mode === "parallel" ? "" : "disabled"}">
            <span>Concurrent encodes</span>
            <input id="parallelism" type="number" min="2" max="8" value="${state.settings.parallelism}" ${state.settings.mode !== "parallel" ? "disabled" : ""} />
          </label>
          <div class="safety-note"><span>${icons.spark}</span><p><strong>Review comes first.</strong> Originals remain untouched until you explicitly remove them.</p></div>
          <button class="button primary wide" data-action="start-job" ${count ? "" : "disabled"}>
            Start compression ${icons.chevron}
          </button>
          ${count ? "" : `<button class="text-button" data-view="library">Return to the library to select videos</button>`}
        </aside>
      </div>
    </section>
  `;
}

function estimatePanel() {
  const selectedVideos = state.videos
    .filter((video) => state.selected.has(video.path))
    .sort((a, b) => b.size - a.size);
  const representative = selectedVideos[0];
  if (!representative) return "";
  const estimate =
    state.estimate?.path === representative.path ? state.estimate : null;
  return `
    <section class="estimate-panel">
      <div>
        <span>Sample estimate</span>
        <strong title="${escapeHTML(representative.name)}">${escapeHTML(representative.name)}</strong>
        <small>${selectedVideos.length > 1 ? "Largest selected video" : "Selected video"} · three short samples when duration allows</small>
      </div>
      ${
        estimate
          ? `
            <dl class="estimate-result">
              <div><dt>Projected output</dt><dd>${formatBytes(estimate.projectedBytes)}</dd></div>
              <div><dt>Confidence range</dt><dd>${formatBytes(estimate.lowerBytes)}–${formatBytes(estimate.upperBytes)}</dd></div>
              <div><dt>Projected saving</dt><dd class="${estimate.savedBytes < 0 ? "bad" : ""}">${estimate.savedBytes < 0 ? "+" : "−"}${formatBytes(Math.abs(estimate.savedBytes))} · ${formatPercent(estimate.savedPercent)}</dd></div>
              <div><dt>Encode time</dt><dd>about ${formatDuration(estimate.estimatedSeconds)} · ${estimate.encodingSpeed.toFixed(2)}×</dd></div>
            </dl>
            <small class="estimate-method">${estimate.cached ? "Cached" : "Measured now"} from ${estimate.sampleCount} sample${estimate.sampleCount === 1 ? "" : "s"} (${formatDuration(estimate.totalSampleSeconds)} total) at ${estimate.samplePositions.map(formatDuration).join(", ")}. Estimates vary with scene complexity.</small>`
          : `<p>Measure representative sections with the current recipe before committing to the full encode.</p>`
      }
      <button class="button quiet wide" data-action="estimate" ${state.estimating ? "disabled" : ""}>
        ${state.estimating ? `<span class="spinner"></span> Encoding samples…` : estimate ? "Refresh estimate" : "Estimate size & time"}
      </button>
    </section>
  `;
}

function encoderOptions() {
  return state.health?.encoders?.length
    ? state.health.encoders
    : [
        {
          id: "libx264",
          label: "H.264 · x264",
          codec: "H.264",
          hardware: false,
          vendor: "CPU",
          description: "Best compatibility and a dependable default.",
        },
      ];
}

function selectedEncoder() {
  return (
    encoderOptions().find((encoder) => encoder.id === state.settings.videoEncoder) ||
    encoderOptions()[0]
  );
}

function encoderPicker() {
  const options = encoderOptions();
  const software = options.filter((encoder) => !encoder.hardware);
  const hardware = options.filter((encoder) => encoder.hardware);
  const optionMarkup = (encoder) =>
    `<option value="${escapeHTML(encoder.id)}" ${encoder.id === state.settings.videoEncoder ? "selected" : ""}>${escapeHTML(encoder.label)} · ${encoder.vendor}</option>`;
  return `
    <div class="encoder-select-panel">
      <label for="videoEncoder">Compression engine</label>
      <select id="videoEncoder">
        ${software.length ? `<optgroup label="Software · CPU">${software.map(optionMarkup).join("")}</optgroup>` : ""}
        ${hardware.length ? `<optgroup label="Hardware · GPU">${hardware.map(optionMarkup).join("")}</optgroup>` : ""}
      </select>
      <div class="encoder-summary">
        <span class="encoder-kind">${selectedEncoder().hardware ? "GPU" : "CPU"}</span>
        <p><strong>${escapeHTML(selectedEncoder().codec)}</strong>${escapeHTML(selectedEncoder().description)}</p>
      </div>
    </div>
    ${
      selectedEncoder().hardware
        ? `<p class="encoder-warning">${icons.spark}<span>FFmpeg supports this encoder, but the job still requires a compatible ${escapeHTML(selectedEncoder().vendor)} GPU and driver.</span></p>`
        : selectedEncoder().codec.includes("H.265")
          ? `<p class="encoder-warning">${icons.spark}<span>HEVC usually produces smaller files, but browser playback support varies.</span></p>`
          : ""
    }
  `;
}

function recipeButton(key, title, copy, crf, preset) {
  const active = state.settings.crf === crf && state.settings.preset === preset;
  return `<button class="${active ? "active" : ""}" data-recipe="${key}" data-crf="${crf}" data-preset="${preset}"><strong>${title}</strong><small>${copy}</small></button>`;
}

function selectField(id, label, options) {
  return `<label><span>${label}</span><select id="${id}">${options
    .map(([value, title]) => `<option value="${value}" ${state.settings[id] === value ? "selected" : ""}>${title}</option>`)
    .join("")}</select></label>`;
}

function queueView() {
  const jobs = queueJobs();
  const reviews = pendingReviewTasks().length;
  return `
    <section class="page">
      ${pageHeader("Encoding activity", "The compression queue.", "Follow every encode without babysitting the terminal. Running jobs refresh automatically.")}
      ${
        jobs.length
          ? `<div class="jobs">${jobs.map(jobCard).join("")}</div>`
          : `<div class="empty-state compact"><div class="empty-orbit">${icons.queue}<i></i></div><h2>No active jobs.</h2><p>${reviews ? `${reviews} completed video${reviews === 1 ? " is" : "s are"} waiting for review.` : "Select videos in the library and configure your next run."}</p><button class="button primary" data-view="${reviews ? "review" : "library"}">${reviews ? "Review outputs" : "Open library"}</button></div>`
      }
    </section>
  `;
}

function jobCard(job) {
  const running = job.status === "queued" || job.status === "running";
  const controllable = running || job.status === "paused";
  const visibleTasks =
    controllable || job.status === "interrupted" || job.status === "cancelled"
      ? job.tasks
      : job.tasks.filter((task) => task.state === "failed");
  const hasPendingReviews = job.tasks.some(
    (task) => task.state === "completed" && !task.reviewDecision,
  );
  const finished = job.tasks.filter((task) => task.state === "completed" || task.state === "failed").length;
  const progress = jobProgress(job);
  return `
    <article class="job-card" data-job-card="${job.id}">
      <header>
        <div class="job-state ${job.status}"><i></i>${job.status.replaceAll("_", " ")}</div>
        <div><strong>${finished} / ${job.tasks.length}</strong><span> files</span></div>
        <div><strong>${job.settings.mode}</strong><span> execution</span></div>
        <div class="job-savings"><strong>${job.totalOutputBytes ? formatBytes(job.savedBytes) : "Calculating"}</strong><span> saved</span></div>
      </header>
      <div class="overall-progress"><i style="width:${progress}%"></i></div>
      ${jobControls(job)}
      <div class="task-list">
        ${visibleTasks.map((task) => taskRow(task, job)).join("")}
      </div>
      ${
        job.status.startsWith("completed")
          ? `<footer><span>${job.status === "completed" ? icons.check : "!"} ${job.status === "completed" ? "Finished" : "Finished with errors"}</span>${hasPendingReviews ? `<button class="button quiet" data-view="review">Review outputs</button>` : ""}</footer>`
          : ""
      }
    </article>
  `;
}

function jobControls(job) {
  const retryable = job.tasks.some((task) =>
    ["failed", "interrupted", "cancelled"].includes(task.state),
  );
  const hasQueued = job.tasks.some((task) => task.state === "queued");
  const active = ["queued", "running", "paused"].includes(job.status);
  return `
    <div class="job-controls">
      ${
        job.status === "paused"
          ? `<button class="button quiet" data-action="resume-job" data-job="${job.id}" ${hasQueued ? "" : "disabled"}>Resume</button>`
          : ["queued", "running"].includes(job.status)
            ? `<button class="button quiet" data-action="pause-job" data-job="${job.id}">Pause queue</button>
               <button class="button quiet" data-action="stop-after-current" data-job="${job.id}">Stop after current</button>`
            : ""
      }
      ${retryable ? `<button class="button quiet" data-action="retry-job" data-job="${job.id}">Retry unfinished</button>` : ""}
      ${
        active
          ? `<button class="button danger subtle" data-action="cancel-job" data-job="${job.id}">Cancel job</button>`
          : `<button class="text-button" data-action="clear-job" data-job="${job.id}">Clear from history</button>`
      }
      ${
        active
          ? `<label class="job-concurrency"><span>Concurrency</span><input type="number" min="1" max="8" value="${job.settings.parallelism}" data-job-concurrency="${job.id}" /></label>`
          : ""
      }
    </div>
  `;
}

function taskRow(task, job) {
  const displayState = task.rejected ? "compressed copy rejected" : task.speed || task.state;
  const retryable = ["failed", "interrupted", "cancelled"].includes(task.state);
  const cancellable = ["queued", "running", "interrupted"].includes(task.state);
  return `
    <div class="task-row" data-task-row="${task.id}">
      <div class="task-icon ${task.rejected ? "rejected" : task.state}">${task.rejected ? "×" : task.state === "completed" ? icons.check : task.state === "failed" ? "!" : icons.play}</div>
      <div class="task-main">
        <div><strong>${escapeHTML(task.name)}</strong><span>${escapeHTML(displayState)}</span></div>
        <div class="task-progress"><i style="width:${task.progress * 100}%"></i></div>
        ${task.error ? `<p class="task-error">${escapeHTML(task.error)}</p>` : ""}
      </div>
      <div class="task-size">
        <strong>${task.outputBytes ? formatBytes(task.outputBytes) : `${Math.round(task.progress * 100)}%`}</strong>
        <span>${task.outputBytes ? `${task.savedPercent >= 0 ? "↓" : "↑"} ${formatPercent(task.savedPercent)}` : formatBytes(task.inputBytes)}</span>
      </div>
      <div class="task-controls">
        ${
          task.state === "queued"
            ? `<button data-action="reorder-task" data-direction="up" data-job="${job.id}" data-task="${task.id}" title="Move up">↑</button>
               <button data-action="reorder-task" data-direction="down" data-job="${job.id}" data-task="${task.id}" title="Move down">↓</button>`
            : ""
        }
        ${retryable ? `<button data-action="retry-task" data-job="${job.id}" data-task="${task.id}" title="Retry">↻</button>` : ""}
        ${cancellable ? `<button data-action="cancel-task" data-job="${job.id}" data-task="${task.id}" title="Cancel">×</button>` : ""}
      </div>
    </div>
  `;
}

function reviewView() {
  const tasks = pendingReviewTasks();
  const history = reviewHistoryTasks();
  const totalSaved = tasks.reduce((sum, task) => sum + task.savedBytes, 0);
  return `
    <section class="page">
      ${pageHeader(
        "Quality control",
        "Keep what looks right.",
        "Compare both versions, inspect the saving, and make the final call. Nothing is removed automatically.",
      )}
      ${cleanupSettingsPanel(tasks, history)}
      ${
        tasks.length
          ? `
            <div class="review-summary">
              <div><span>Ready to review</span><strong>${tasks.length}</strong></div>
              <div><span>Total space saved</span><strong>${formatBytes(totalSaved)}</strong></div>
              <div><span>Average reduction</span><strong>${formatPercent(tasks.reduce((sum, task) => sum + task.savedPercent, 0) / tasks.length)}</strong></div>
            </div>
            <div class="review-list">${tasks.map(reviewRow).join("")}</div>`
          : history.length
            ? `<div class="empty-state compact"><div class="empty-orbit">${icons.check}<i></i></div><h2>Everything is reviewed.</h2><p>Recoverable actions remain available in the history below.</p></div>`
            : `<div class="empty-state compact"><div class="empty-orbit">${icons.review}<i></i></div><h2>Nothing to compare yet.</h2><p>Completed encodes will appear here with both versions ready to inspect.</p><button class="button primary" data-view="queue">View queue</button></div>`
      }
      ${history.length ? reviewHistory(history) : ""}
    </section>
  `;
}

function cleanupSettingsPanel(pending, history) {
  const recoverable = history.filter((task) => task.undoAvailable);
  const recoverableBytes = recoverable.reduce(
    (total, task) =>
      total + (task.reviewDecision === "approved" ? task.inputBytes : task.outputBytes),
    0,
  );
  const canEmpty = recoverable.length > 0 && pending.length === 0;
  return `
    <section class="cleanup-settings">
      <div>
        <p class="eyebrow">File cleanup</p>
        <h2>Choose what removal means</h2>
        <small>This setting applies to future Approve and Reject actions.</small>
      </div>
      <label>
        <span>Cleanup method</span>
        <select id="cleanupMode" ${state.savingCleanupMode ? "disabled" : ""}>
          <option value="recovery" ${state.cleanupMode === "recovery" ? "selected" : ""}>Squeeze recovery folder · Undo available</option>
          <option value="permanent" ${state.cleanupMode === "permanent" ? "selected" : ""}>Delete permanently · No Undo</option>
        </select>
      </label>
      <div class="recovery-summary">
        <span>Recovery folder</span>
        <strong>${recoverable.length} file${recoverable.length === 1 ? "" : "s"} · ${formatBytes(recoverableBytes)}</strong>
        <small>${escapeHTML(state.health?.root || "Media root")}/.squeeze-trash/files</small>
      </div>
      <button class="button danger subtle" data-action="empty-recovery" ${canEmpty && !state.emptyingRecovery ? "" : "disabled"} title="${pending.length ? "Review every completed output first" : recoverable.length ? "Permanently delete all recoverable files" : "Recovery folder is empty"}">
        ${state.emptyingRecovery ? `<span class="spinner"></span> Cleaning…` : "Empty recovery folder"}
      </button>
      ${
        state.cleanupMode === "permanent"
          ? `<p class="cleanup-warning">Permanent mode bypasses the recovery folder. Approve and Reject cannot be undone.</p>`
          : ""
      }
    </section>
  `;
}

function historyDayKey(task) {
  const date = new Date(task.reviewedAt || task.jobCreatedAt);
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function historyDaysAgo(key) {
  const [year, month, day] = key.split("-").map(Number);
  const today = new Date();
  today.setHours(0, 0, 0, 0);
  return Math.round((today - new Date(year, month - 1, day)) / 86_400_000);
}

function historyDayLabel(key) {
  const [year, month, day] = key.split("-").map(Number);
  const daysAgo = historyDaysAgo(key);
  if (daysAgo === 0) return "Today";
  if (daysAgo === 1) return "Yesterday";
  return new Date(year, month - 1, day).toLocaleDateString(undefined, {
    weekday: "short",
    day: "numeric",
    month: "short",
    ...(year === new Date().getFullYear() ? {} : { year: "numeric" }),
  });
}

function historyMonthLabel(key) {
  const [year, month] = key.split("-").map(Number);
  const date = new Date(year, month - 1, 1);
  const today = new Date();
  if (year === today.getFullYear() && month === today.getMonth() + 1) {
    return `Earlier in ${date.toLocaleDateString(undefined, { month: "long" })}`;
  }
  return date.toLocaleDateString(undefined, { month: "long", year: "numeric" });
}

// Bytes a decision actually freed: approving removes the original, so the
// saving counts; keeping both or rejecting leaves the source size unchanged.
function freedBytes(task) {
  return task.reviewDecision === "approved" ? Math.max(0, task.savedBytes) : 0;
}

// Groups history (newest first) into day groups for the last week and month
// groups, each holding its days, for anything older.
function historyGroups(history) {
  const groups = [];
  for (const task of history) {
    const dayKey = historyDayKey(task);
    const recent = historyDaysAgo(dayKey) < 7;
    const key = recent ? dayKey : dayKey.slice(0, 7);
    let group = groups.at(-1);
    if (group?.key !== key) {
      group = { key, month: !recent, tasks: [], days: [] };
      groups.push(group);
    }
    group.tasks.push(task);
    if (group.month) {
      if (group.days.at(-1)?.key !== dayKey) group.days.push({ key: dayKey, month: false, tasks: [] });
      group.days.at(-1).tasks.push(task);
    }
  }
  return groups;
}

function historyGroupOpen(group, defaultOpen) {
  return defaultOpen !== state.historyDaysToggled.has(group.key);
}

function historyGroupHead(group, open) {
  const count = group.tasks.length;
  const freed = group.tasks.reduce((sum, task) => sum + freedBytes(task), 0);
  const undoable = group.tasks.filter((task) => task.undoAvailable).length;
  return `
    <button class="history-day-head ${group.month ? "month" : ""}" data-action="toggle-history-day" data-day="${group.key}" aria-expanded="${open}">
      <span class="history-chevron">${icons.chevron}</span>
      <strong>${escapeHTML(group.month ? historyMonthLabel(group.key) : historyDayLabel(group.key))}</strong>
      <span>${count} decision${count === 1 ? "" : "s"}</span>
      ${undoable ? `<span class="history-undoable">${undoable} undoable</span>` : ""}
      ${freed ? `<em>${formatBytes(freed)} freed</em>` : `<em class="none">Nothing freed</em>`}
    </button>`;
}

function historyGroup(group, defaultOpen) {
  const open = historyGroupOpen(group, defaultOpen);
  const body = !open
    ? ""
    : group.month
      ? group.days.map((day) => historyGroup(day, false)).join("")
      : group.tasks.map(reviewHistoryRow).join("");
  return `
    <div class="history-day ${group.month ? "history-month" : ""} ${open ? "open" : ""}">
      ${historyGroupHead(group, open)}
      ${body}
    </div>`;
}

function reviewHistory(history) {
  const totalFreed = history.reduce((sum, task) => sum + freedBytes(task), 0);
  const groups = historyGroups(history);
  return `
    <section class="review-history">
      <header>
        <div><p class="eyebrow">Review history</p><h2>Recent decisions</h2></div>
        <small>${history.length} decision${history.length === 1 ? "" : "s"} · ${formatBytes(totalFreed)} freed</small>
      </header>
      <div class="history-scroll">
        ${groups.map((group, index) => historyGroup(group, index === 0 && !group.month)).join("")}
      </div>
    </section>
  `;
}

function reviewHistoryRow(task) {
  const permanentlyDeleted =
    task.cleanupMode === "permanent" || task.cleanupMode === "recovery_purged";
  const labels = task.reviewDecision === "kept_both"
    ? "Both versions kept"
    : task.reviewDecision === "approved"
      ? permanentlyDeleted
        ? "Original permanently deleted"
        : "Original moved to Squeeze recovery folder"
      : permanentlyDeleted
        ? "Compressed copy permanently deleted"
        : "Compressed copy moved to Squeeze recovery folder";
  return `
    <article>
      <div><strong>${escapeHTML(task.name)}</strong><small>${escapeHTML(labels)}</small></div>
      <time>${task.reviewedAt ? new Date(task.reviewedAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "Reviewed"}</time>
      ${
        task.undoAvailable
          ? `<button class="button quiet" data-action="undo-review" data-job="${task.jobId}" data-task="${task.id}">Undo & restore</button>`
          : `<span class="history-final">${permanentlyDeleted ? "Permanent" : "No undo needed"}</span>`
      }
    </article>
  `;
}

function reviewRow(task) {
  const increased = task.savedBytes < 0;
  return `
    <article class="review-row">
      <img src="${thumbnailURL(task.outputPath)}" alt="" />
      <div class="review-copy">
        <p>${task.originalDeleted ? "Original removed" : "Ready for review"}</p>
        <h3>${escapeHTML(task.name)}</h3>
        <span>${escapeHTML(task.outputPath)}</span>
      </div>
      <div class="size-journey">
        <div><small>Original</small><strong>${formatBytes(task.inputBytes)}</strong></div>
        <span>${icons.chevron}</span>
        <div><small>Compressed</small><strong>${formatBytes(task.outputBytes)}</strong></div>
      </div>
      <div class="saving ${increased ? "bad" : ""}">
        <strong>${increased ? "+" : "−"}${formatPercent(task.savedPercent)}</strong>
        <span>${increased ? "larger" : `${formatBytes(task.savedBytes)} saved`}</span>
      </div>
      <button class="button primary" data-action="compare" data-job="${task.jobId}" data-task="${task.id}">
        Compare ${icons.chevron}
      </button>
    </article>
  `;
}

function compareDialog() {
  const task = state.compare;
  const preview = task.id === "preview";
  if (preview) return previewDialog(task);
  const permanentCleanup = state.cleanupMode === "permanent";
  return `
    <div class="modal-backdrop compare-backdrop">
      <section class="modal compare-modal" role="dialog" aria-modal="true" aria-labelledby="compare-title">
        <header>
          <div><p class="eyebrow">Side-by-side review</p><h2 id="compare-title">${escapeHTML(task.name)}</h2></div>
          <button class="modal-close" data-action="close-compare" aria-label="Close">×</button>
        </header>
        <div class="compare-grid">
          ${videoPane("Original", task.inputPath, formatBytes(task.inputBytes))}
          ${videoPane("Compressed", task.outputPath, formatBytes(task.outputBytes), "new")}
        </div>
        <div class="compare-controls">
          <button class="button quiet" data-action="sync-play">${icons.play} Play together</button>
          <div class="speed-controls" aria-label="Playback speed">
            <button class="button quiet" data-action="playback-slower" title="Slow playback down">− Slower</button>
            <output id="playback-rate">1×</output>
            <button class="button quiet" data-action="playback-faster" title="Speed playback up">Faster +</button>
          </div>
          <label><input type="checkbox" id="sync-seek" checked /> Keep playback synchronized</label>
          <div class="compare-saving"><span>Space saved</span><strong>${formatBytes(task.savedBytes)} · ${formatPercent(task.savedPercent)}</strong></div>
        </div>
        <footer>
          <p>${permanentCleanup ? "Permanent cleanup is enabled. Removed files cannot be restored." : "Removed files go to the Squeeze recovery folder and can be restored from Review history."}</p>
          <button class="button danger subtle" data-action="reject-compressed" data-job="${task.jobId}" data-task="${task.id}" ${task.originalDeleted ? "disabled" : ""}>
            Reject · ${permanentCleanup ? "delete compressed" : "move compressed to recovery"}
          </button>
          <button class="button danger" data-action="delete-original" data-job="${task.jobId}" data-task="${task.id}" ${task.originalDeleted ? "disabled" : ""}>
            ${task.originalDeleted ? "Original removed" : `Approve · ${permanentCleanup ? "delete original" : "move original to recovery"}`}
          </button>
          <button class="button primary" data-action="keep-both" data-job="${task.jobId}" data-task="${task.id}">Keep both</button>
        </footer>
      </section>
    </div>
  `;
}

function previewDialog(video) {
  return `
    <div class="modal-backdrop compare-backdrop">
      <section class="modal preview-modal" role="dialog" aria-modal="true" aria-labelledby="preview-title">
        <header>
          <div><p class="eyebrow">Library preview</p><h2 id="preview-title">${escapeHTML(video.name)}</h2></div>
          <button class="modal-close" data-action="close-compare" aria-label="Close">×</button>
        </header>
        <div class="preview-body">
          <div class="preview-player">
            <video controls autoplay preload="metadata" data-playback-video src="${mediaURL(video.inputPath)}"></video>
            <small>${escapeHTML(video.inputPath)}</small>
          </div>
          <aside class="media-info" data-media-info aria-live="polite"><p class="media-info-note">Reading file details…</p></aside>
        </div>
        <footer class="preview-controls">
          <div class="speed-controls" aria-label="Playback speed">
            <button class="button quiet" data-action="playback-slower">− Slower</button>
            <output id="playback-rate">1×</output>
            <button class="button quiet" data-action="playback-faster">Faster +</button>
          </div>
          <button class="button primary" data-action="close-compare">Close preview</button>
        </footer>
      </section>
    </div>
  `;
}

async function loadMediaInfo(path) {
  let html;
  try {
    html = mediaInfoHTML(await api(`/api/media-info?path=${encodeURIComponent(path)}`));
  } catch (error) {
    html = `<p class="media-info-note">${escapeHTML(error.message)}</p>`;
  }
  if (state.compare?.id !== "preview" || state.compare.inputPath !== path) return;
  const panel = document.querySelector("[data-media-info]");
  if (panel) panel.innerHTML = html;
}

function formatBitrate(bitsPerSecond) {
  if (!bitsPerSecond) return "";
  return bitsPerSecond >= 10_000_000
    ? `${(bitsPerSecond / 1_000_000).toFixed(1)} Mb/s`
    : `${Math.round(bitsPerSecond / 1000).toLocaleString()} kb/s`;
}

function mediaInfoHTML(info) {
  const rows = (pairs) => pairs
    .filter(([, value]) => value)
    .map(([label, value]) => `<div><dt>${label}</dt><dd>${escapeHTML(value)}</dd></div>`)
    .join("");
  const streamTitle = { video: "Video", audio: "Audio", subtitle: "Subtitles" };
  const streams = info.streams.map((stream) => {
    const codec = [stream.codecLong || stream.codec, stream.tag && `(${stream.tag})`].filter(Boolean).join(" ");
    const color = [stream.colorSpace, stream.colorTransfer, stream.colorPrimaries]
      .filter((value) => value && value !== "unknown");
    const pairs = [
      ["Codec", codec],
      ["Profile", stream.profile],
      ["Resolution", stream.width && stream.height ? `${stream.width}×${stream.height}` : ""],
      ["Frame rate", stream.fps ? `${stream.fps} fps` : ""],
      ["Pixel format", [stream.pixelFormat, stream.bitDepth && `${stream.bitDepth}-bit`].filter(Boolean).join(" · ")],
      ["Color", [...new Set(color)].join(" / ")],
      ["Channels", [stream.channels, stream.channelLayout && `(${stream.channelLayout})`].filter(Boolean).join(" ")],
      ["Sample rate", stream.sampleRate ? `${(stream.sampleRate / 1000).toLocaleString()} kHz` : ""],
      ["Bitrate", formatBitrate(stream.bitrate)],
      ["Language", stream.language === "und" ? "" : stream.language],
      ["Title", stream.title],
    ];
    return `
      <section>
        <h3>${streamTitle[stream.type] || stream.type || "Stream"} <small>stream ${stream.index}</small></h3>
        <dl>${rows(pairs)}</dl>
      </section>
    `;
  }).join("");
  return `
    <section>
      <h3>File</h3>
      <dl>${rows([
        ["Container", info.format],
        ["Duration", formatDuration(info.duration)],
        ["Size", info.size ? formatBytes(info.size) : ""],
        ["Overall bitrate", formatBitrate(info.bitrate)],
      ])}</dl>
    </section>
    ${streams}
  `;
}

function videoPane(label, path, size, badge = "") {
  return `
    <div class="video-pane">
      <div class="pane-label"><span>${label}</span><strong>${size}</strong>${badge ? `<i>New</i>` : ""}</div>
      <video controls preload="metadata" data-playback-video data-compare-video src="${mediaURL(path)}"></video>
      <small>${escapeHTML(path)}</small>
    </div>
  `;
}

async function openFolderDialog(path = state.chosenFolder) {
  if (!state.health?.rootSelected) {
    await pickRoot();
    return;
  }
  try {
    state.folder = await api(`/api/folders?path=${encodeURIComponent(path)}`);
    state.folderDialog = true;
    render();
  } catch (error) {
    toast(error.message, "bad");
  }
}

async function loadRecentFolders() {
  try {
    const result = await api("/api/recent-folders");
    state.recentFolders = result.folders || [];
  } catch {
    state.recentFolders = [];
  }
}

async function loadSavedFilters() {
  try {
    const result = await api("/api/saved-filters");
    state.savedFilters = result.filters || [];
  } catch {
    state.savedFilters = [];
  }
}

async function loadCleanupSettings() {
  const result = await api("/api/settings/cleanup");
  state.cleanupMode = result.mode || "recovery";
  state.recovery = result.recovery || { count: 0, bytes: 0, pendingReviews: 0 };
}

async function updateCleanupMode(mode) {
  if (state.savingCleanupMode || !["recovery", "permanent"].includes(mode)) return;
  state.savingCleanupMode = true;
  try {
    const result = await api("/api/settings/cleanup", {
      method: "PUT",
      body: JSON.stringify({ mode }),
    });
    state.cleanupMode = result.mode;
    toast(
      mode === "permanent"
        ? "Future review removals will be permanent"
        : "Future review removals will use the Squeeze recovery folder",
      mode === "permanent" ? "bad" : "good",
    );
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.savingCleanupMode = false;
    render();
  }
}

async function emptyRecoveryFolder() {
  const recoverable = reviewHistoryTasks().filter((task) => task.undoAvailable);
  if (!recoverable.length || state.emptyingRecovery) return;
  const estimatedBytes = recoverable.reduce(
    (total, task) =>
      total + (task.reviewDecision === "approved" ? task.inputBytes : task.outputBytes),
    0,
  );
  if (
    !window.confirm(
      `Permanently delete ${recoverable.length} recovered file${recoverable.length === 1 ? "" : "s"} (${formatBytes(estimatedBytes)})? Undo will no longer be possible.`,
    )
  ) {
    return;
  }
  state.emptyingRecovery = true;
  render();
  try {
    const result = await api("/api/recovery", { method: "DELETE" });
    await loadJobs(false);
    await loadCleanupSettings();
    toast(
      result.removed
        ? `Recovery folder cleaned · ${formatBytes(result.freedBytes)} freed`
        : "Recovery folder is already empty",
    );
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.emptyingRecovery = false;
    render();
  }
}

async function saveCurrentFilter() {
  const name = document.querySelector("#filterPresetName")?.value.trim();
  if (!name) {
    toast("Enter a name for this filter preset", "bad");
    document.querySelector("#filterPresetName")?.focus();
    return;
  }
  try {
    const saved = await api("/api/saved-filters", {
      method: "POST",
      body: JSON.stringify({ name, filters: state.filters }),
    });
    await loadSavedFilters();
    state.activeSavedFilter = saved.id;
    toast(`Saved filter “${saved.name}”`);
    render();
  } catch (error) {
    toast(error.message, "bad");
  }
}

function applySavedFilter() {
  const saved = state.savedFilters.find(
    (item) => String(item.id) === String(state.activeSavedFilter),
  );
  if (!saved?.filters) return;
  state.filters = { ...EMPTY_FILTERS, ...saved.filters };
  state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
  saveLibraryPreferences();
  render();
}

async function deleteSavedFilter() {
  const saved = state.savedFilters.find(
    (item) => String(item.id) === String(state.activeSavedFilter),
  );
  if (!saved || !window.confirm(`Delete the saved filter “${saved.name}”?`)) return;
  try {
    await api(`/api/saved-filters/${saved.id}`, { method: "DELETE" });
    state.activeSavedFilter = "";
    await loadSavedFilters();
    toast("Saved filter deleted");
    render();
  } catch (error) {
    toast(error.message, "bad");
  }
}

async function pickRoot() {
  if (state.picking) return;
  state.picking = true;
  render();
  try {
    const result = await api("/api/folders/pick", {
      method: "POST",
      body: JSON.stringify({}),
    });
    if (result.cancelled) return;
    state.health = result;
    state.rootInput = result.root;
    state.rootDialog = false;
    state.chosenFolder = ".";
    state.videos = [];
    state.selected.clear();
    state.folder = await api("/api/folders?path=.");
    toast(`Media folder selected: ${result.rootName}`);
    await scan();
    await loadJobs(false);
    await loadCleanupSettings();
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.picking = false;
    render();
  }
}

async function setRootFromInput(pathOverride = "", recentFolder = null) {
  if (state.settingRoot) return;
  const input = document.querySelector("[data-root-input]");
  state.rootInput = pathOverride || input?.value.trim() || state.rootInput.trim();
  if (!state.rootInput) {
    toast("Enter a folder path", "bad");
    input?.focus();
    return;
  }
  state.settingRoot = true;
  render();
  try {
    const result = await api("/api/root", {
      method: "POST",
      body: JSON.stringify({ path: state.rootInput }),
    });
    state.health = result;
    state.rootInput = result.root;
    state.rootDialog = false;
    state.chosenFolder = recentFolder?.scanPath || ".";
    state.recursive = recentFolder?.recursive ?? true;
    state.videos = [];
    state.selected.clear();
    state.folder = await api(`/api/folders?path=${encodeURIComponent(state.chosenFolder)}`);
    toast(`Media folder selected: ${result.rootName}`);
    await scan();
    await loadJobs(false);
    await loadCleanupSettings();
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.settingRoot = false;
    render();
  }
}

async function scan() {
  state.scanning = true;
  state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
  state.folderDialog = false;
  state.selected.clear();
  saveLibraryPreferences();
  render();
  try {
    const result = await api("/api/scan", {
      method: "POST",
      body: JSON.stringify({ path: state.chosenFolder, recursive: state.recursive }),
    });
    state.videos = result.videos;
    state.scanStats = { probed: result.probed || 0, reused: result.reused || 0 };
    saveLibraryCache();
    await loadRecentFolders();
    if (result.warnings?.length) toast(`${result.warnings.length} file(s) could not be read`, "bad");
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.scanning = false;
    render();
  }
}

function readSettings() {
  const byId = (id) => document.querySelector(`#${id}`);
  if (!byId("crf")) return;
  state.settings.crf = Number(byId("crf").value);
  state.settings.videoEncoder = byId("videoEncoder").value;
  state.settings.preset = byId("preset").value;
  state.settings.maxHeight = Number(byId("maxHeight").value);
  state.settings.audio = byId("audio").value;
  state.settings.audioBitrate = Number(byId("audioBitrate").value);
  state.settings.container = byId("container").value;
  state.settings.postfix = byId("postfix").value;
  state.settings.parallelism = Number(byId("parallelism")?.value || 1);
}

async function estimateSelectedVideo() {
  readSettings();
  const video = state.videos
    .filter((item) => state.selected.has(item.path))
    .sort((a, b) => b.size - a.size)[0];
  if (!video || state.estimating) return;
  state.estimating = true;
  state.estimate = null;
  render();
  try {
    state.estimate = await api("/api/estimates", {
      method: "POST",
      body: JSON.stringify({ path: video.path, settings: state.settings }),
    });
    toast(state.estimate.cached ? "Reused the matching sample estimate" : "Sample estimate is ready");
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.estimating = false;
    render();
  }
}

async function startJob() {
  readSettings();
  try {
    const job = await api("/api/jobs", {
      method: "POST",
      body: JSON.stringify({ paths: [...state.selected], settings: state.settings }),
    });
    state.jobs.unshift(job);
    state.selected.clear();
    state.view = "queue";
    toast("Compression job started");
    render();
    pollJobs();
  } catch (error) {
    toast(error.message, "bad");
  }
}

async function controlJob(jobID, action, payload = {}) {
  try {
    await api(`/api/jobs/${jobID}/${action}`, {
      method: "POST",
      body: JSON.stringify(payload),
    });
    await loadJobs(false);
    render();
    pollJobs();
  } catch (error) {
    toast(error.message, "bad");
  }
}

async function clearJob(jobID) {
  try {
    await api(`/api/jobs/${jobID}`, { method: "DELETE" });
    await loadJobs(false);
    toast("Job cleared from history");
    render();
  } catch (error) {
    toast(error.message, "bad");
  }
}

// Flags library videos whose encode grew past the source without waiting for
// a rescan; the server keeps the same mark in its media index.
function markGrownVideos() {
  const grown = new Map();
  for (const job of state.jobs) {
    for (const task of job.tasks) {
      if (task.outputGrew) grown.set(task.inputPath, job.settings);
    }
  }
  let changed = false;
  for (const video of state.videos) {
    const settings = grown.get(video.path);
    if (!settings || video.outputGrewAt) continue;
    video.outputGrewAt = new Date().toISOString();
    video.outputGrewNote = `${settings.videoEncoder} quality ${settings.crf} made it bigger than the original`;
    changed = true;
  }
  if (changed) saveLibraryCache();
}

async function loadJobs(renderAfter = true) {
  try {
    const previous = new Map(state.jobs.map((job) => [job.id, job]));
    const data = await api("/api/jobs");
    state.jobs = data.jobs;
    markGrownVideos();
    for (const job of state.jobs) {
      const old = previous.get(job.id);
      if (
        old &&
        (old.status === "queued" || old.status === "running") &&
        job.status.startsWith("completed")
      ) {
        const failed = job.tasks.filter((task) => task.state === "failed").length;
        if (failed) {
          toast(`Compression finished with ${failed} failed file${failed === 1 ? "" : "s"}`, "bad");
        } else {
          toast(
            `Compression complete · ${formatBytes(job.savedBytes)} saved (${formatPercent(job.savedPercent)})`,
          );
        }
      }
    }
    if (state.compare) {
      const fresh = pendingReviewTasks().find(
        (task) => task.id === state.compare.id && task.jobId === state.compare.jobId,
      );
      if (fresh) state.compare = fresh;
    }
    if (renderAfter && !state.compare) render();
  } catch {
    // The persistent connection indicator and next user action will surface errors.
  }
}

let pollTimer;
let renderedJobsKey = "";

// Everything the pages show about jobs except the live progress of running
// tasks; when only progress moved, polling patches it instead of re-rendering.
function jobsLayoutKey() {
  return JSON.stringify(state.jobs, (key, value) =>
    key === "progress" || key === "speed" ? undefined : value,
  );
}

function jobProgress(job) {
  return job.tasks.length
    ? (job.tasks.reduce((sum, task) => sum + task.progress, 0) / job.tasks.length) * 100
    : 0;
}

function patchJobProgress() {
  for (const job of activeJobs()) {
    const card = document.querySelector(`[data-job-card="${job.id}"]`);
    if (!card) continue;
    card.querySelector(".overall-progress i").style.width = `${jobProgress(job)}%`;
    for (const task of job.tasks) {
      if (task.state !== "running") continue;
      const row = card.querySelector(`[data-task-row="${task.id}"]`);
      if (!row) continue;
      row.querySelector(".task-progress i").style.width = `${task.progress * 100}%`;
      row.querySelector(".task-main span").textContent = task.speed || task.state;
      if (!task.outputBytes) row.querySelector(".task-size strong").textContent = `${Math.round(task.progress * 100)}%`;
    }
  }
}
const ACTIVE_POLL_INTERVAL = 3000;
// With no active job, keep checking slowly so a job queued from another tab
// (or before this tab loaded its list) still starts the progress updates.
const IDLE_POLL_INTERVAL = 15000;

async function pollJobs() {
  clearTimeout(pollTimer);
  if (!state.compare) {
    const wasActive = activeJobs().length > 0;
    await loadJobs(false);
    if (
      (wasActive || activeJobs().length) &&
      !state.compare &&
      (state.view === "queue" || state.view === "review")
    ) {
      // A full render of a long queue blocks the page for seconds on a busy
      // machine, so a progress-only change patches the bars in place.
      if (jobsLayoutKey() !== renderedJobsKey) render();
      else if (state.view === "queue") patchJobProgress();
    }
  }
  // A call made while this one waited set its own timer; keep a single loop.
  clearTimeout(pollTimer);
  pollTimer = setTimeout(pollJobs, activeJobs().length ? ACTIVE_POLL_INTERVAL : IDLE_POLL_INTERVAL);
}

function findReview(jobId, taskId) {
  return pendingReviewTasks().find((task) => task.jobId === jobId && task.id === taskId);
}

function setupComparisonSync() {
  const videos = [...document.querySelectorAll("[data-compare-video]")];
  if (videos.length !== 2) return;
  const [master, follower] = videos;
  const listeners = [];
  const internalSeeks = new WeakSet();
  let animationFrame;

  const syncEnabled = () => document.querySelector("#sync-seek")?.checked;
  const listen = (element, event, handler) => {
    element.addEventListener(event, handler);
    listeners.push(() => element.removeEventListener(event, handler));
  };
  const setTime = (video, time) => {
    if (!Number.isFinite(time)) return;
    internalSeeks.add(video);
    video.currentTime = Math.min(time, Number.isFinite(video.duration) ? video.duration : time);
    const clear = () => internalSeeks.delete(video);
    video.addEventListener("seeked", clear, { once: true });
    setTimeout(clear, 500);
  };
  const alignTo = (source, target) => {
    setTime(target, source.currentTime);
    target.playbackRate = selectedPlaybackRate;
  };

  for (const [source, target] of [
    [master, follower],
    [follower, master],
  ]) {
    listen(source, "seeking", () => {
      if (!syncEnabled() || internalSeeks.has(source)) return;
      alignTo(source, target);
    });
    listen(source, "play", () => {
      if (!syncEnabled()) return;
      if (Math.abs(target.currentTime - source.currentTime) > PLAY_SYNC_DRIFT_SECONDS) {
        alignTo(source, target);
      }
      target.playbackRate = selectedPlaybackRate;
      if (target.paused) target.play().catch(() => {});
    });
    listen(source, "pause", () => {
      if (syncEnabled() && !target.paused && !source.ended) target.pause();
    });
  }

  const maintainSync = () => {
    if (syncEnabled() && !master.paused && !follower.paused) {
      const drift = follower.currentTime - master.currentTime;
      if (Math.abs(drift) > HARD_SYNC_DRIFT_SECONDS) {
        if (!internalSeeks.has(follower)) setTime(follower, master.currentTime);
        follower.playbackRate = selectedPlaybackRate;
      } else {
        const correction = Math.max(-0.04, Math.min(0.04, drift * 0.2));
        follower.playbackRate = selectedPlaybackRate * (1 - correction);
        master.playbackRate = selectedPlaybackRate;
      }
    } else {
      videos.forEach((video) => {
        video.playbackRate = selectedPlaybackRate;
      });
    }
    animationFrame = requestAnimationFrame(maintainSync);
  };
  animationFrame = requestAnimationFrame(maintainSync);

  comparisonSyncCleanup = () => {
    cancelAnimationFrame(animationFrame);
    listeners.forEach((remove) => remove());
  };
}

function openComparison(task) {
  if (!task) return;
  if (comparisonSyncCleanup) {
    comparisonSyncCleanup();
    comparisonSyncCleanup = null;
  }
  document.querySelector(".compare-backdrop")?.remove();
  state.compare = task;
  document.querySelector(".shell")?.insertAdjacentHTML("beforeend", compareDialog());
  setupComparisonSync();
}

function closeComparison() {
  if (comparisonSyncCleanup) {
    comparisonSyncCleanup();
    comparisonSyncCleanup = null;
  }
  document.querySelectorAll("[data-compare-video]").forEach((video) => video.pause());
  document.querySelector(".compare-backdrop")?.remove();
  state.compare = null;
  pollJobs();
}

function adjustPlaybackRate(change) {
  const videos = [...document.querySelectorAll("[data-playback-video]")];
  if (!videos.length) return;
  selectedPlaybackRate = Math.min(3, Math.max(0.25, selectedPlaybackRate + change));
  videos.forEach((video) => {
    video.defaultPlaybackRate = selectedPlaybackRate;
    video.playbackRate = selectedPlaybackRate;
  });
  const output = document.querySelector("#playback-rate");
  if (output) output.textContent = `${Number(selectedPlaybackRate.toFixed(2))}×`;
}

app.addEventListener("click", async (event) => {
  const viewButton = event.target.closest("[data-view]");
  if (viewButton) {
    if (state.view === "encode") readSettings();
    state.view = viewButton.dataset.view;
    render();
    return;
  }

  const recipe = event.target.closest("[data-recipe]");
  if (recipe) {
    readSettings();
    state.settings.crf = Number(recipe.dataset.crf);
    state.settings.preset = recipe.dataset.preset;
    state.estimate = null;
    render();
    return;
  }

  const folderButton = event.target.closest("[data-folder]");
  if (folderButton) {
    await openFolderDialog(folderButton.dataset.folder);
    return;
  }

  const actionButton = event.target.closest("[data-action]");
  if (!actionButton) return;
  const action = actionButton.dataset.action;
  if (action === "open-root-dialog") {
    state.rootInput = state.health?.root || state.rootInput;
    state.rootDialog = true;
    render();
    setTimeout(() => document.querySelector("[data-root-input]")?.focus(), 0);
  }
  if (action === "close-root-dialog" && event.target === actionButton) {
    state.rootDialog = false;
    render();
  }
  if (action === "set-root") await setRootFromInput();
  if (action === "pick-root") await pickRoot();
  if (action === "open-folder") await openFolderDialog();
  if (action === "close-folder" && event.target === actionButton) {
    state.folderDialog = false;
    render();
  }
  if (action === "choose-current") {
    state.chosenFolder = state.folder.path;
    await scan();
  }
  if (action === "scan") await scan();
  if (action === "set-layout") {
    state.libraryLayout = actionButton.dataset.layout;
    saveLibraryPreferences();
    render();
  }
  if (action === "sort-library") {
    const field = actionButton.dataset.sort;
    if (state.sort === field) {
      state.sortDirection = state.sortDirection === "asc" ? "desc" : "asc";
    } else {
      state.sort = field;
      state.sortDirection = field === "name" ? "asc" : "desc";
    }
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
  }
  if (action === "toggle-filters") {
    state.filtersOpen = !state.filtersOpen;
    render();
  }
  if (action === "clear-filters") {
    state.filters = { ...EMPTY_FILTERS };
    state.activeSavedFilter = "";
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
  }
  if (action === "save-filter") await saveCurrentFilter();
  if (action === "apply-saved-filter") applySavedFilter();
  if (action === "delete-saved-filter") await deleteSavedFilter();
  if (action === "select-top") {
    const count = Math.max(1, Math.floor(Number(state.bulkCount) || 1));
    state.selected.clear();
    sortedVideos()
      .slice(0, count)
      .forEach((video) => state.selected.add(video.path));
    updateSelectionUI();
  }
  if (action === "select-target") {
    const target = Math.max(0, Number(state.reclaimTargetGB) || 0) * 1_000_000_000;
    state.selected.clear();
    let total = 0;
    for (const video of sortedVideos()) {
      state.selected.add(video.path);
      total += video.size;
      if (total >= target) break;
    }
    updateSelectionUI();
  }
  if (action === "invert-selection") {
    sortedVideos().forEach((video) => {
      if (state.selected.has(video.path)) state.selected.delete(video.path);
      else state.selected.add(video.path);
    });
    updateSelectionUI();
  }
  if (action === "clear-selection") {
    state.selected.clear();
    updateSelectionUI();
  }
  if (action === "estimate") await estimateSelectedVideo();
  if (action === "load-more-videos") loadMoreLibraryVideos();
  if (action === "toggle-history-day") {
    const day = actionButton.dataset.day;
    state.historyDaysToggled.has(day)
      ? state.historyDaysToggled.delete(day)
      : state.historyDaysToggled.add(day);
    render();
  }
  if (action === "select-video") {
    const path = actionButton.dataset.path;
    actionButton.checked ? state.selected.add(path) : state.selected.delete(path);
    updateSelectionUI();
  }
  if (action === "toggle-video") {
    if (event.target.closest(".card-check")) return;
    const path = actionButton.dataset.path;
    state.selected.has(path) ? state.selected.delete(path) : state.selected.add(path);
    updateSelectionUI();
  }
  if (action === "select-all") {
    const visible = sortedVideos();
    if (actionButton.checked) visible.forEach((video) => state.selected.add(video.path));
    else visible.forEach((video) => state.selected.delete(video.path));
    updateSelectionUI();
  }
  if (action === "preview") {
    const video = state.videos.find((item) => item.path === actionButton.dataset.path);
    selectedPlaybackRate = 1;
    openComparison({
      ...video,
      id: "preview",
      jobId: "",
      inputPath: video.path,
      outputPath: video.path,
      inputBytes: video.size,
      outputBytes: video.size,
      savedBytes: 0,
      savedPercent: 0,
      originalDeleted: true,
    });
    loadMediaInfo(video.path);
  }
  if (action === "start-job") await startJob();
  if (action === "pause-job") await controlJob(actionButton.dataset.job, "pause");
  if (action === "stop-after-current") {
    await controlJob(actionButton.dataset.job, "pause", { stopAfterCurrent: true });
  }
  if (action === "resume-job") await controlJob(actionButton.dataset.job, "resume");
  if (action === "retry-job") await controlJob(actionButton.dataset.job, "retry");
  if (action === "retry-task") {
    await controlJob(actionButton.dataset.job, "retry", { taskId: actionButton.dataset.task });
  }
  if (action === "cancel-job") {
    if (window.confirm("Cancel this job? Running FFmpeg processes will be stopped and partial outputs removed.")) {
      await controlJob(actionButton.dataset.job, "cancel");
    }
  }
  if (action === "cancel-task") {
    await controlJob(actionButton.dataset.job, "cancel", { taskId: actionButton.dataset.task });
  }
  if (action === "reorder-task") {
    await controlJob(actionButton.dataset.job, "reorder", {
      taskId: actionButton.dataset.task,
      direction: actionButton.dataset.direction,
    });
  }
  if (action === "clear-job") await clearJob(actionButton.dataset.job);
  if (action === "empty-recovery") await emptyRecoveryFolder();
  if (action === "compare") {
    selectedPlaybackRate = 1;
    openComparison(findReview(actionButton.dataset.job, actionButton.dataset.task));
  }
  if (action === "close-compare") {
    closeComparison();
  }
  if (action === "sync-play") {
    const videos = [...document.querySelectorAll("[data-compare-video]")];
    if (videos.some((video) => video.paused)) {
      const time = videos[0].currentTime;
      const playback = videos.map((video) => {
        video.currentTime = time;
        return video.play();
      });
      Promise.allSettled(playback);
      actionButton.innerHTML = "Ⅱ Pause together";
    } else {
      videos.forEach((video) => video.pause());
      actionButton.innerHTML = `${icons.play} Play together`;
    }
  }
  if (action === "playback-slower") adjustPlaybackRate(-0.25);
  if (action === "playback-faster") adjustPlaybackRate(0.25);
  if (action === "keep-both") {
    try {
      await api("/api/reviews/keep-both", {
        method: "POST",
        body: JSON.stringify({
          jobId: actionButton.dataset.job,
          taskId: actionButton.dataset.task,
        }),
      });
      state.compare = null;
      await loadJobs(false);
      await loadCleanupSettings();
      toast("Review complete; both versions kept");
      render();
      pollJobs();
    } catch (error) {
      toast(error.message, "bad");
    }
  }
  if (action === "reject-compressed") {
    const permanent = state.cleanupMode === "permanent";
    const confirmed = window.confirm(
      permanent
        ? "Reject this result and permanently delete the compressed copy? The original will be kept, but this cannot be undone."
        : "Reject this result and move only the compressed copy to the Squeeze recovery folder? The original will be kept and this can be undone.",
    );
    if (!confirmed) return;
    try {
      await api("/api/reviews/reject", {
        method: "POST",
        body: JSON.stringify({
          jobId: actionButton.dataset.job,
          taskId: actionButton.dataset.task,
          cleanupMode: state.cleanupMode,
          confirm: true,
        }),
      });
      state.compare = null;
      await loadJobs(false);
      await loadCleanupSettings();
      toast(
        permanent
          ? "Compressed copy permanently deleted"
          : "Compressed copy moved to the Squeeze recovery folder",
      );
      render();
      pollJobs();
    } catch (error) {
      toast(error.message, "bad");
    }
  }
  if (action === "delete-original") {
    const permanent = state.cleanupMode === "permanent";
    const confirmed = window.confirm(
      permanent
        ? "Approve this result and permanently delete the original? The compressed output will remain, but this cannot be undone."
        : "Approve this result and move the original to the Squeeze recovery folder? The compressed output will remain and this can be undone.",
    );
    if (!confirmed) return;
    try {
      await api("/api/reviews/delete-original", {
        method: "POST",
        body: JSON.stringify({
          jobId: actionButton.dataset.job,
          taskId: actionButton.dataset.task,
          cleanupMode: state.cleanupMode,
          confirm: true,
        }),
      });
      await loadJobs(false);
      await loadCleanupSettings();
      toast(
        permanent
          ? "Original permanently deleted"
          : "Original moved to the Squeeze recovery folder",
      );
      state.compare = null;
      render();
      pollJobs();
    } catch (error) {
      toast(error.message, "bad");
    }
  }
  if (action === "undo-review") {
    try {
      await api("/api/reviews/undo", {
        method: "POST",
        body: JSON.stringify({
          jobId: actionButton.dataset.job,
          taskId: actionButton.dataset.task,
        }),
      });
      await loadJobs(false);
      await loadCleanupSettings();
      toast("File restored from the Squeeze recovery folder");
      render();
    } catch (error) {
      toast(error.message, "bad");
    }
  }
});

app.addEventListener("change", async (event) => {
  if (event.target.id === "sync-seek") {
    const videos = [...document.querySelectorAll("[data-compare-video]")];
    videos.forEach((video) => {
      video.playbackRate = selectedPlaybackRate;
    });
    if (event.target.checked && videos.length === 2) {
      videos[1].currentTime = videos[0].currentTime;
      if (!videos[0].paused) videos[1].play().catch(() => {});
    }
  }
  if (event.target.id === "videoEncoder") {
    readSettings();
    state.settings.videoEncoder = event.target.value;
    state.estimate = null;
    render();
  }
  if (event.target.id === "cleanupMode") {
    await updateCleanupMode(event.target.value);
  }
  if (event.target.id === "recursive") {
    state.recursive = event.target.checked;
    scan();
  }
  if (event.target.id === "recentFolder") {
    const recent = state.recentFolders.find((folder) => folder.path === event.target.value);
    if (recent) await setRootFromInput(recent.path, recent);
  }
  if (event.target.id === "sort") {
    state.sort = event.target.value;
    state.sortDirection = state.sort === "name" ? "asc" : "desc";
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
  }
  if (event.target.id === "savedFilter") {
    state.activeSavedFilter = event.target.value;
    render();
  }
  if (event.target.matches("select[data-filter], input[type='checkbox'][data-filter]")) {
    const key = event.target.dataset.filter;
    state.filters[key] =
      event.target.type === "checkbox" ? event.target.checked : event.target.value;
    state.activeSavedFilter = "";
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
  }
  if (event.target.name === "mode") {
    readSettings();
    state.settings.mode = event.target.value;
    state.estimate = null;
    if (state.settings.mode === "sequential") state.settings.parallelism = 1;
    else if (state.settings.parallelism < 2) state.settings.parallelism = 2;
    render();
  }
  if (
    ["preset", "maxHeight", "audio", "audioBitrate", "container", "postfix", "parallelism"].includes(
      event.target.id,
    )
  ) {
    readSettings();
    state.estimate = null;
    render();
  }
  if (event.target.matches("[data-job-concurrency]")) {
    await controlJob(event.target.dataset.jobConcurrency, "concurrency", {
      parallelism: Number(event.target.value),
    });
  }
});

app.addEventListener("input", (event) => {
  if (event.target.matches("[data-root-input]")) {
    state.rootInput = event.target.value;
  }
  if (event.target.id === "search") {
    state.search = event.target.value;
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    const position = event.target.selectionStart;
    render();
    const input = document.querySelector("#search");
    input.focus();
    input.setSelectionRange(position, position);
  }
  if (event.target.matches("input[data-filter]:not([type='checkbox'])")) {
    const key = event.target.dataset.filter;
    const position = event.target.selectionStart;
    state.filters[key] = event.target.value;
    state.activeSavedFilter = "";
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
    const input = document.querySelector(`input[data-filter="${key}"]`);
    input?.focus();
    if (position !== null && ["text", "search"].includes(input?.type)) {
      input.setSelectionRange(position, position);
    }
  }
  if (event.target.id === "bulkCount") {
    state.bulkCount = Math.max(1, Math.floor(Number(event.target.value) || 1));
  }
  if (event.target.id === "reclaimTarget") {
    state.reclaimTargetGB = Math.max(0, Number(event.target.value) || 0);
  }
  if (event.target.id === "crf") {
    state.settings.crf = Number(event.target.value);
    state.estimate = null;
    document.querySelector("#crf-output").textContent = event.target.value;
    document.querySelector(".estimate-result")?.remove();
  }
});

app.addEventListener("keydown", (event) => {
  if (event.target.matches("[data-root-input]") && event.key === "Enter") {
    event.preventDefault();
    setRootFromInput();
  }
});

async function init() {
  render();
  try {
    const health = await api("/api/health");
    state.health = health;
    restoreLibraryPreferences(health);
    if (!health.encoders?.some((encoder) => encoder.id === state.settings.videoEncoder)) {
      state.settings.videoEncoder = health.encoders?.[0]?.id || "libx264";
    }
    state.rootInput = health.root || state.rootInput;

    const jobsPromise = api("/api/jobs");
    const recentFoldersPromise = api("/api/recent-folders");
    const savedFiltersPromise = api("/api/saved-filters");
    const cleanupSettingsPromise = api("/api/settings/cleanup");
    let folder = state.folder;
    if (health.rootSelected) {
      try {
        folder = await api(`/api/folders?path=${encodeURIComponent(state.chosenFolder)}`);
      } catch {
        state.chosenFolder = ".";
        folder = await api("/api/folders?path=.");
        saveLibraryPreferences();
        toast("The previous folder is unavailable; showing the media root", "bad");
      }
    }
    const [jobs, recentFolders, savedFilters, cleanupSettings] = await Promise.all([
      jobsPromise,
      recentFoldersPromise,
      savedFiltersPromise,
      cleanupSettingsPromise,
    ]);
    state.folder = folder;
    state.jobs = jobs.jobs;
    state.recentFolders = recentFolders.folders || [];
    state.savedFilters = savedFilters.filters || [];
    state.cleanupMode = cleanupSettings.mode || "recovery";
    state.recovery =
      cleanupSettings.recovery || { count: 0, bytes: 0, pendingReviews: 0 };
    const restoredFromCache = health.rootSelected && restoreLibraryCache(health);
    render();
    pollJobs();
    if (health.rootSelected && !restoredFromCache) {
      await scan();
    }
  } catch (error) {
    toast(error.message, "bad");
  }
}

init();
