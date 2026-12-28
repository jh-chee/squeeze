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
  verdict: "",
});

const state = {
  view: "library",
  health: null,
  folder: { path: ".", parent: ".", folders: [] },
  chosenFolder: ".",
  recursive: true,
  videos: [],
  selected: new Set(),
  sort: "saving",
  sortDirection: "desc",
  focusPath: "",
  folderPrefix: "",
  encodeOpen: false,
  reviewTab: "waiting",
  compareMode: "wipe",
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
  scanProblems: [],
  problemsDialog: false,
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
let startingJob = false;
const HARD_SYNC_DRIFT_SECONDS = 0.05;
const HARD_SYNC_COOLDOWN_MS = 1000;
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
  pause: `<svg viewBox="0 0 24 24"><path d="M8 6v12M16 6v12"/></svg>`,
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
  if (["saving", "opportunity", "bitrate", "size", "duration", "resolution", "name"].includes(preferences.sort)) {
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
  const total = Math.round(seconds);
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const rest = total % 60;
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

function toast(message, tone = "good", action) {
  const item = document.createElement("div");
  item.className = `toast ${tone}`;
  item.innerHTML = `<span>${tone === "good" ? icons.check : "!"}</span>${escapeHTML(message)}`;
  if (action) {
    const button = document.createElement("button");
    button.className = "toast-action";
    button.textContent = action.label;
    button.addEventListener("click", () => {
      item.remove();
      action.run();
    });
    item.append(button);
  }
  document.querySelector("#toast-region").append(item);
  setTimeout(() => item.remove(), action ? 10000 : 4500);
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

// Library rows show where a file is in the queue; files with a status are
// skipped when a new encode starts, because their output is taken.
function jobStatusByPath() {
  const status = new Map();
  for (const job of state.jobs) {
    for (const task of job.tasks) {
      if (task.state === "queued" && job.status !== "cancelled") status.set(task.inputPath, "Queued");
      else if (task.state === "running") status.set(task.inputPath, "Compressing");
      else if (task.state === "completed" && !task.reviewDecision) {
        status.set(task.inputPath, "In review");
        status.set(task.outputPath, "Compressed copy");
      }
    }
  }
  return status;
}

function encodableVideos() {
  const status = jobStatusByPath();
  return selectedVideos().filter((video) => !status.has(video.path));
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

function libraryRoots() {
  return state.health?.roots || [];
}

function trashPath(root) {
  const separator = /^[A-Za-z]:\\|^\\\\/.test(root) ? "\\" : "/";
  return [root, ".squeeze-trash", "files"].join(separator);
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

const CODEC_LABELS = {
  h264: "H.264",
  hevc: "HEVC",
  av1: "AV1",
  vp9: "VP9",
  vp8: "VP8",
  prores: "ProRes",
  mpeg4: "MPEG-4",
  mpeg2video: "MPEG-2",
  mjpeg: "MJPEG",
};
const MODERN_CODECS = new Set(["hevc", "av1", "vp9"]);
const VERDICTS = {
  worth: { label: "Worth it", tone: "good", group: "worth" },
  modest: { label: "Modest gain", tone: "mid", group: "modest" },
  little: { label: "Little gain", tone: "warn", group: "low" },
  grow: { label: "Will grow", tone: "warn", group: "low" },
  grew: { label: "Grew before", tone: "warn", group: "low" },
  modern: { label: "Modern codec", tone: "off", group: "modern" },
  unknown: { label: "Unknown", tone: "off", group: "" },
};
const VERDICT_FILTERS = [
  ["", "All"],
  ["worth", "Worth it"],
  ["modest", "Modest gain"],
  ["low", "Little gain"],
  ["modern", "Modern codec"],
];
const RECIPES = [
  ["quality", "High quality", 19, "slow"],
  ["balanced", "Balanced", 23, "medium"],
  ["smaller", "Smaller", 28, "slow"],
];
const mediaInfoCache = new Map();
let analysisCache = new WeakMap();
let analysisKey = "";

function codecLabel(codec) {
  return CODEC_LABELS[codec] || (codec || "video").toUpperCase();
}

function videoBitrate(video) {
  return video.bitrate || Math.round((video.bytesPerSecond || 0) * 8);
}

function resolutionLabel(width, height) {
  const short = Math.min(width, height);
  if (!short) return "—";
  if (short >= 2000) return "4K";
  return `${short}p`;
}

function bitsPerPixel(video) {
  const pixelsPerSecond = video.width * video.height * (video.fps || 30);
  return pixelsPerSecond > 0 ? videoBitrate(video) / pixelsPerSecond : 0;
}

function encoderFor(settings) {
  return encoderOptions().find((encoder) => encoder.id === settings.videoEncoder) || encoderOptions()[0];
}

// Rough bits per pixel an encode lands on: HEVC needs about 60% of H.264 for
// the same look, and every 6 CRF steps halve or double the size.
function targetBitsPerPixel(settings = state.settings) {
  const efficient = /265|HEVC|AV1/i.test(encoderFor(settings).codec);
  return (efficient ? 0.06 : 0.1) * 2 ** ((23 - settings.crf) / 6);
}

function estimateOutput(video, settings = state.settings) {
  if (!(video.duration > 0) || !(video.width > 0) || !(video.height > 0)) return null;
  const scale =
    settings.maxHeight && video.height > settings.maxHeight ? (settings.maxHeight / video.height) ** 2 : 1;
  const videoBits = targetBitsPerPixel(settings) * video.width * video.height * scale * (video.fps || 30);
  const audioBits =
    settings.audio === "none" ? 0 : settings.audio === "aac" ? settings.audioBitrate * 1000 : 160_000;
  return Math.round(((videoBits + audioBits) * video.duration) / 8);
}

function analysis(video) {
  const { crf, videoEncoder, maxHeight, audio, audioBitrate } = state.settings;
  const key = `${crf}|${videoEncoder}|${maxHeight}|${audio}|${audioBitrate}`;
  if (key !== analysisKey) {
    analysisCache = new WeakMap();
    analysisKey = key;
  }
  let result = analysisCache.get(video);
  if (result) return result;
  const estimate = estimateOutput(video);
  const saving = estimate ? 1 - estimate / video.size : 0;
  let verdict = "unknown";
  if (video.outputGrewAt) verdict = "grew";
  else if (!estimate) verdict = "unknown";
  else if (estimate >= video.size) verdict = "grow";
  else if (MODERN_CODECS.has(video.codec) && saving < 0.5) verdict = "modern";
  else if (saving >= 0.5) verdict = "worth";
  else if (saving >= 0.15) verdict = "modest";
  else verdict = "little";
  result = { estimate, saving, verdict, freed: estimate ? Math.max(0, video.size - estimate) : 0 };
  analysisCache.set(video, result);
  return result;
}

function verdictReason(video, result) {
  const parts = [];
  const bpp = bitsPerPixel(video);
  if (bpp) {
    parts.push(
      `${formatBitrate(videoBitrate(video))} for ${resolutionLabel(video.width, video.height)} at ${Math.round(video.fps || 30)} fps is ${bpp.toFixed(2)} bits per pixel.`,
    );
  }
  parts.push(
    `${escapeHTML(selectedEncoder().label)} at quality ${state.settings.crf} usually lands near ${targetBitsPerPixel().toFixed(3)}.`,
  );
  if (result.verdict === "grew") parts.push(escapeHTML(video.outputGrewNote || "A previous encode came out bigger than the original."));
  if (result.verdict === "grow") parts.push("The source is already lean, so an encode would likely be bigger.");
  if (result.verdict === "modern") parts.push("It already uses an efficient codec, so re-encoding gains little.");
  if (result.verdict === "unknown") parts.push("The scan could not read its length or frame size.");
  return parts.join(" ");
}

function formatRemaining(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return "";
  if (seconds < 60) return "under a minute left";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `about ${minutes} min left`;
  return `about ${Math.floor(minutes / 60)} h ${minutes % 60} min left`;
}

function taskRemaining(task) {
  const speed = parseFloat(task.speed);
  return speed > 0 && task.duration ? formatRemaining((task.duration * (1 - task.progress)) / speed) : "";
}

function directoryOf(path) {
  const index = String(path).lastIndexOf("/");
  return index > 0 ? path.slice(0, index) : "";
}

function folderLabel(directory) {
  return directory === "." || !directory ? "Top level" : directory;
}

function runningTasks() {
  return state.jobs.flatMap((job) =>
    job.tasks.filter((task) => task.state === "running").map((task) => ({ task, job })),
  );
}

function selectedVideos() {
  return state.videos.filter((video) => state.selected.has(video.path));
}

function shell(content) {
  const library = state.view === "library" && state.health?.rootSelected;
  return `
    <div class="shell ${library ? "with-inspector" : ""}">
      <aside class="sidebar">
        <button class="brand" data-view="library" aria-label="Squeeze library"><b>S</b>Squeeze</button>
        ${navHTML()}
        ${state.health?.rootSelected && state.videos.length ? folderTree() : ""}
        <div class="side-foot">
          ${miniProgress()}
          ${rootFoot()}
        </div>
      </aside>
      <main class="main">${content}</main>
      ${library ? inspector() : ""}
      ${library && state.encodeOpen ? encodeSheet() : ""}
      ${state.folderDialog ? folderDialog() : ""}
      ${state.rootDialog ? rootPathDialog() : ""}
      ${state.problemsDialog ? problemsDialog() : ""}
      ${state.compare?.id === "preview" ? previewDialog(state.compare) : ""}
    </div>
  `;
}

function navHTML() {
  const reviews = pendingReviewTasks().length;
  const running = runningTasks().length;
  const queued = activeJobs().length;
  const queueBadge = running
    ? `<span class="live">${running} running</span>`
    : queued
      ? "queued"
      : "";
  return `
    <nav class="nav" aria-label="Primary navigation">
      ${navItem("library", "Library", icons.library, state.videos.length ? state.videos.length.toLocaleString() : "")}
      ${navItem("queue", "Queue", icons.queue, queueBadge)}
      ${navItem("review", "Review", icons.review, reviews || "")}
    </nav>
  `;
}

function navItem(view, label, icon, badge = "") {
  return `
    <button class="nav-item ${state.view === view ? "active" : ""}" data-view="${view}">
      ${icon}<span>${label}</span>${badge ? `<em>${badge}</em>` : ""}
    </button>
  `;
}

function folderTree() {
  const totals = new Map();
  const add = (key, size) => totals.set(key, (totals.get(key) || 0) + size);
  const prefix = state.folderPrefix;
  const top = prefix ? prefix.split("/")[0] : "";
  for (const video of state.videos) {
    const parts = video.directory === "." ? ["."] : video.directory.split("/");
    add(parts[0], video.size);
    if (top && parts[0] === top && parts.length > 1) add(`${top}/${parts[1]}`, video.size);
  }
  const all = state.videos.reduce((sum, video) => sum + video.size, 0);
  const keys = [...totals.keys()].filter((key) => !key.includes("/")).sort((a, b) => totals.get(b) - totals.get(a));
  const item = (key, label, sub = false) => `
    <button class="${sub ? "sub" : ""} ${prefix === key ? "active" : ""}" data-action="set-folder-prefix" data-prefix="${escapeHTML(key)}" title="${escapeHTML(key || "All videos")}">
      <span>${escapeHTML(label)}</span><em>${formatBytes(key ? totals.get(key) : all)}</em>
    </button>`;
  return `
    <div class="tree">
      <p class="side-label">Folders</p>
      ${item("", "All videos")}
      ${keys
        .map((key) => {
          const children = key === top
            ? [...totals.keys()].filter((child) => child.startsWith(`${key}/`)).sort((a, b) => totals.get(b) - totals.get(a))
            : [];
          return item(key, key === "." ? "Top level" : key) + children.map((child) => item(child, child.slice(key.length + 1), true)).join("");
        })
        .join("")}
    </div>
  `;
}

function miniProgress() {
  const first = runningTasks()[0];
  if (!first) return `<div data-mini hidden></div>`;
  const { task } = first;
  return `
    <button class="mini" data-mini data-view="queue" title="Open the queue">
      <strong>${escapeHTML(task.name)}</strong>
      <span class="bar"><i style="width:${task.progress * 100}%"></i></span>
      <small>${Math.round(task.progress * 100)}%${task.speed ? ` · ${escapeHTML(task.speed)}` : ""}${taskRemaining(task) ? ` · ${taskRemaining(task)}` : ""}</small>
    </button>
  `;
}

function rootFoot() {
  if (!state.health?.rootSelected) return "";
  const locked = rootChangeLocked();
  return `
    <div class="root-foot">
      ${
        libraryRoots().length > 1
          ? `<span class="ltr" title="${escapeHTML(libraryRoots().map((root) => root.path).join("\n"))}">${libraryRoots().length} folders</span>`
          : `<span title="${escapeHTML(state.health.root)}"><bdi>${escapeHTML(state.health.root)}</bdi></span>`
      }
      <button class="link" data-action="open-root-dialog" title="Add, remove or switch media folders">Folders</button>
    </div>
  `;
}

function patchSidebar() {
  const nav = document.querySelector(".sidebar .nav");
  if (nav) nav.outerHTML = navHTML();
  const mini = document.querySelector("[data-mini]");
  if (mini) mini.outerHTML = miniProgress();
}

const SCROLL_AREAS = [".table-scroll", ".sheet-body", ".history-scroll", ".inspector", ".review-list", ".page-scroll", ".review-main"];

function render() {
  if (comparisonSyncCleanup) {
    comparisonSyncCleanup();
    comparisonSyncCleanup = null;
  }
  if (libraryLoadObserver) {
    libraryLoadObserver.disconnect();
    libraryLoadObserver = null;
  }
  if (state.view === "review" && state.reviewTab === "waiting" && state.compare?.id !== "preview") {
    const pending = pendingReviewTasks();
    state.compare = (state.compare && findReview(state.compare.jobId, state.compare.id)) || pending[0] || null;
  }
  const content =
    state.view === "library" ? libraryView() : state.view === "queue" ? queueView() : reviewView();
  // Polling and edits re-render the page; keep every scroll area where the user left it.
  const scrolls = SCROLL_AREAS.map((selector) => document.querySelector(selector)?.scrollTop ?? 0);
  app.innerHTML = shell(content);
  renderedJobsKey = jobsLayoutKey();
  SCROLL_AREAS.forEach((selector, index) => {
    const element = document.querySelector(selector);
    if (element) element.scrollTop = scrolls[index];
  });
  if (state.view === "library") {
    requestAnimationFrame(setupLibraryInfiniteScroll);
    if (state.selected.size) syncSelectAll();
    const focused = focusedVideo();
    if (focused) fillMediaInfo(focused.path);
  }
  if (state.view === "review" && state.compare && state.compare.id !== "preview") {
    setupComparisonSync();
    fillReviewDiff(state.compare);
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

function filteredVideos({ ignoreVerdict = false } = {}) {
  const term = state.search.trim().toLowerCase();
  const filters = state.filters;
  const prefix = state.folderPrefix;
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
    if (prefix && video.directory !== prefix && !video.directory.startsWith(`${prefix}/`)) return false;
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
    if (!ignoreVerdict && filters.verdict && VERDICTS[analysis(video).verdict].group !== filters.verdict) return false;
    return true;
  });
}

function sortedVideos() {
  const list = filteredVideos();
  const selectors = {
    saving: (video) => analysis(video).freed,
    opportunity: (video) => video.bytesPerSecond,
    bitrate: (video) => videoBitrate(video),
    size: (video) => video.size,
    duration: (video) => video.duration,
    resolution: (video) => video.width * video.height,
    name: (video) => video.name.toLowerCase(),
  };
  const selector = selectors[state.sort] || selectors.saving;
  return [...list].sort((a, b) => {
    const av = selector(a);
    const bv = selector(b);
    const comparison = typeof av === "string" ? av.localeCompare(bv) : av - bv;
    return state.sortDirection === "asc" ? comparison : -comparison;
  });
}

function libraryView() {
  if (!state.health?.rootSelected) return `<div class="page-center">${rootChooser()}</div>`;
  const videos = sortedVideos();
  const visibleVideos = videos.slice(0, state.libraryVisibleCount);
  if (!videos.some((video) => video.path === state.focusPath)) state.focusPath = videos[0]?.path || "";
  return `
    <header class="topbar">
      ${crumbs()}
      <label class="search">
        <svg viewBox="0 0 24 24"><circle cx="11" cy="11" r="6"/><path d="m16 16 4 4"/></svg>
        <input id="search" value="${escapeHTML(state.search)}" placeholder="Search names and folders" autocomplete="off" />
      </label>
      <button class="btn" data-action="open-folder" title="Scan a different folder inside the media root">Browse</button>
      <button class="btn" data-action="scan" ${state.scanning ? "disabled" : ""}>
        ${state.scanning ? `<span class="spinner"></span> Scanning` : "Rescan"}
      </button>
    </header>
    ${filterBar()}
    ${state.filtersOpen ? advancedFilters() : ""}
    ${state.scanning ? "" : librarySummary(videos)}
    ${state.scanning ? scanSkeleton() : videos.length ? libraryTable(visibleVideos, videos.length) : emptyLibrary()}
    ${state.selected.size ? selectionBar() : ""}
  `;
}

function crumbs() {
  const scope = state.chosenFolder === "." ? "" : state.chosenFolder;
  return `
    <div class="crumbs" title="${escapeHTML(state.health?.root || "")}">
      <span>${escapeHTML(state.health?.rootName || "Library")}</span>
      ${scope ? `<i>/</i><span>${escapeHTML(scope)}</span>` : ""}
      <i>/</i><b>${escapeHTML(state.folderPrefix ? folderLabel(state.folderPrefix) : "All videos")}</b>
      ${state.scanStats ? `<small>${state.scanStats.reused.toLocaleString()} indexed · ${state.scanStats.probed.toLocaleString()} probed</small>` : ""}
    </div>
  `;
}

function activeFilterCount() {
  return Object.keys(EMPTY_FILTERS).filter(
    (key) => key !== "verdict" && String(state.filters[key]) !== String(EMPTY_FILTERS[key]),
  ).length;
}

function filterBar() {
  const counts = {};
  for (const video of filteredVideos({ ignoreVerdict: true })) {
    const group = VERDICTS[analysis(video).verdict].group;
    counts[group] = (counts[group] || 0) + 1;
    counts[""] = (counts[""] || 0) + 1;
  }
  const filterCount = activeFilterCount();
  return `
    <div class="filterbar">
      <div class="chips" role="group" aria-label="Verdict">
        ${VERDICT_FILTERS.map(
          ([value, label]) => `
            <button class="chip ${state.filters.verdict === value ? "on" : ""}" data-action="set-verdict" data-verdict="${value}">
              ${value ? `<i class="dot ${VERDICTS[Object.keys(VERDICTS).find((key) => VERDICTS[key].group === value)].tone}"></i>` : ""}${label}<span>${(counts[value] || 0).toLocaleString()}</span>
            </button>`,
        ).join("")}
      </div>
      <button class="chip ${state.filtersOpen || filterCount ? "on" : ""}" data-action="toggle-filters">Filters${filterCount ? `<span>${filterCount}</span>` : ""}</button>
      <label class="switch" title="Include videos in nested folders when scanning">
        <input type="checkbox" id="recursive" ${state.recursive ? "checked" : ""} /><i></i>Nested folders
      </label>
      ${
        state.savedFilters.length
          ? `<div class="saved"><span>Saved:</span>${state.savedFilters
              .slice(0, 4)
              .map(
                (item) =>
                  `<button class="chip ${String(item.id) === String(state.activeSavedFilter) ? "on" : ""}" data-action="apply-saved" data-id="${item.id}">${escapeHTML(item.name)}</button>`,
              )
              .join("")}</div>`
          : ""
      }
    </div>
  `;
}

function librarySummary(videos) {
  const count = state.scanProblems.length;
  const problems = count
    ? `<button class="chip bad" data-action="open-problems" title="Files this scan could not read">${count.toLocaleString()} unreadable</button>`
    : "";
  if (!videos.length) return problems ? `<div class="summary">${problems}</div>` : "";
  const total = videos.reduce((sum, video) => sum + video.size, 0);
  const groups = { worth: 0, modest: 0, low: 0, modern: 0 };
  let freeable = 0;
  let freeableCount = 0;
  for (const video of videos) {
    const result = analysis(video);
    const group = VERDICTS[result.verdict].group;
    if (group in groups) groups[group] += 1;
    if (group === "worth" || group === "modest") {
      freeable += result.freed;
      freeableCount += 1;
    }
  }
  const legend = [
    ["worth", "good", "Worth it"],
    ["modest", "mid", "Modest"],
    ["low", "warn", "Little gain"],
    ["modern", "off", "Modern codec"],
  ];
  return `
    <div class="summary" title="Estimated from bits per pixel for the current encode settings. Measure samples in Encode for a real number.">
      <span><b>${videos.length.toLocaleString()}</b> video${videos.length === 1 ? "" : "s"} · <b>${formatBytes(total)}</b></span>
      <span>About <b class="accent">${formatBytes(freeable)}</b> to free in <b>${freeableCount.toLocaleString()}</b> file${freeableCount === 1 ? "" : "s"}</span>
      <span class="stack">${legend.map(([key, tone]) => `<i class="${tone}" style="flex:${groups[key]}"></i>`).join("")}</span>
      <span class="legend">${legend.map(([, tone, label]) => `<span><i class="dot ${tone}"></i>${label}</span>`).join("")}</span>
      ${problems}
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
    <label class="field">
      <span>${label}</span>
      <div class="${suffix ? "suffix" : ""}">
        <input data-filter="${key}" type="${type}" value="${escapeHTML(state.filters[key])}" ${type === "number" ? 'min="0" step="any"' : ""} />
        ${suffix ? `<i>${suffix}</i>` : ""}
      </div>
    </label>
  `;
}

function filterSelect(key, label, options) {
  return `
    <label class="field">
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
  const codecs = uniqueVideoValues((video) => video.codec).map((value) => [value, codecLabel(value)]);
  const extensions = uniqueVideoValues((video) => {
    const index = video.name.lastIndexOf(".");
    return index >= 0 ? video.name.slice(index).toLowerCase() : "";
  }).map((value) => [value, value]);
  const folders = uniqueVideoValues((video) => video.directory).map((value) => [value, folderLabel(value)]);
  return `
    <section class="filter-panel">
      <div class="filter-grid">
        ${filterInput("minSizeMB", "Min size", "MB")}
        ${filterInput("maxSizeMB", "Max size", "MB")}
        ${filterInput("minDurationMinutes", "Min length", "min")}
        ${filterInput("maxDurationMinutes", "Max length", "min")}
        ${filterInput("minStorageMBMinute", "Min storage rate", "MB/min")}
        ${filterInput("maxStorageMBMinute", "Max storage rate", "MB/min")}
        ${filterSelect("minHeight", "Min resolution", [
          ["720", "720p"],
          ["1080", "1080p"],
          ["1440", "1440p"],
          ["2160", "2160p / 4K"],
        ])}
        ${filterSelect("codec", "Codec", codecs)}
        ${filterSelect("extension", "Container", extensions)}
        ${filterSelect("folder", "Exact folder", folders)}
        ${filterInput("modifiedAfter", "Modified after", "", "date")}
        ${filterInput("modifiedBefore", "Modified before", "", "date")}
        ${filterInput("includePattern", "Name includes", "", "text")}
        ${filterInput("excludePattern", "Name excludes", "", "text")}
        ${filterSelect("indexStatus", "Latest scan", [
          ["new", "New"],
          ["changed", "Changed"],
          ["unchanged", "Unchanged"],
        ])}
      </div>
      <div class="filter-row">
        <label class="check"><input type="checkbox" data-filter="excludeOutputs" ${state.filters.excludeOutputs ? "checked" : ""} /> Hide files ending in ${escapeHTML(state.settings.postfix || "the output postfix")}</label>
        <label class="check"><input type="checkbox" data-filter="hideOutputGrew" ${state.filters.hideOutputGrew ? "checked" : ""} /> Hide files that grew when compressed</label>
        <button class="btn ghost" data-action="clear-filters">Reset filters</button>
      </div>
      <div class="filter-row">
        <span class="row-label">Select</span>
        <label class="inline">Top <input id="bulkCount" type="number" min="1" max="10000" value="${state.bulkCount}" /></label>
        <button class="btn" data-action="select-top">Select top</button>
        <label class="inline">Up to <input id="reclaimTarget" type="number" min="0.1" step="0.1" value="${state.reclaimTargetGB}" /> GB</label>
        <button class="btn" data-action="select-target">Select to target</button>
        <button class="btn" data-action="invert-selection">Invert</button>
        <small class="faint">Uses all matching videos, including rows not shown yet.</small>
      </div>
      <div class="filter-row">
        <span class="row-label">Saved</span>
        <select id="savedFilter">
          <option value="">Choose a saved filter…</option>
          ${state.savedFilters
            .map(
              (item) =>
                `<option value="${item.id}" ${String(item.id) === String(state.activeSavedFilter) ? "selected" : ""}>${escapeHTML(item.name)}</option>`,
            )
            .join("")}
        </select>
        <button class="btn" data-action="apply-saved-filter" ${state.activeSavedFilter ? "" : "disabled"}>Apply</button>
        <button class="btn" data-action="delete-saved-filter" ${state.activeSavedFilter ? "" : "disabled"}>Delete</button>
        <input id="filterPresetName" maxlength="80" placeholder="Name for the current filter" />
        <button class="btn" data-action="save-filter">Save current</button>
      </div>
    </section>
  `;
}

function libraryTable(videos, total) {
  const all = sortedVideos();
  const selectedCount = all.filter((video) => state.selected.has(video.path)).length;
  return `
    <div class="table-scroll">
      <table class="vtable">
        <thead>
          <tr>
            <th class="col-check"><input type="checkbox" class="cb" data-action="select-all" aria-label="Select all matching" ${selectedCount && selectedCount === all.length ? "checked" : ""} /></th>
            ${sortHeader("name", "Name")}
            ${sortHeader("size", "Size", "num")}
            ${sortHeader("resolution", "Format")}
            <th>Codec</th>
            ${sortHeader("bitrate", "Bitrate", "num")}
            <th>Verdict</th>
            ${sortHeader("saving", "Est. after", "num")}
          </tr>
        </thead>
        <tbody data-library-items data-rendered-count="${videos.length}">
          ${videoRows(videos)}
        </tbody>
      </table>
      ${libraryLoadMore(videos.length, total)}
    </div>
  `;
}

function sortHeader(field, label, className = "") {
  const active = state.sort === field;
  const ariaSort = active ? (state.sortDirection === "asc" ? "ascending" : "descending") : "none";
  return `
    <th class="${className}" aria-sort="${ariaSort}">
      <button data-action="sort-library" data-sort="${field}" class="${active ? "active" : ""}">
        ${label}${active ? `<span>${state.sortDirection === "asc" ? "↑" : "↓"}</span>` : ""}
      </button>
    </th>
  `;
}

function afterCell(video, result) {
  if (!result.estimate) return `<span class="faint">—</span>`;
  if (result.estimate >= video.size) return `<span class="warn">+${formatBytes(result.estimate - video.size)}</span>`;
  if (result.verdict === "modern" || result.verdict === "little") return `<span class="faint">~${formatBytes(result.estimate)}</span>`;
  return `<span class="after"><b>~${formatBytes(result.estimate)}</b> · −${Math.round(result.saving * 100)}%</span>`;
}

function videoRows(videos) {
  const status = jobStatusByPath();
  return videos.map((video) => videoRow(video, status)).join("");
}

function videoRow(video, status) {
  const checked = state.selected.has(video.path);
  const result = analysis(video);
  const verdict = VERDICTS[result.verdict];
  const path = escapeHTML(video.path);
  const jobStatus = status.get(video.path) || "";
  const chip = jobStatus
    ? `<span class="jobstate ${jobStatus === "Queued" || jobStatus === "Compressing" ? "active" : ""}">${jobStatus}</span>`
    : "";
  return `
    <tr class="vrow ${checked ? "selected" : ""} ${video.path === state.focusPath ? "focus" : ""}" data-action="focus-video" data-path="${path}" data-job-status="${jobStatus}">
      <td class="col-check"><input type="checkbox" class="cb" data-action="select-video" data-path="${path}" ${checked ? "checked" : ""} aria-label="Select ${escapeHTML(video.name)}" /></td>
      <td>
        <div class="namecell">
          <img class="thumb" src="${thumbnailURL(video.path)}" alt="" loading="lazy" />
          <div><strong title="${escapeHTML(video.name)}">${escapeHTML(video.name)}</strong><small>${chip}${escapeHTML(folderLabel(video.directory))} · ${formatDuration(video.duration)}</small></div>
        </div>
      </td>
      <td class="num">${formatBytes(video.size)}</td>
      <td title="${video.width}×${video.height}">${resolutionLabel(video.width, video.height)} <span class="faint">${video.fps ? Math.round(video.fps) : ""}</span></td>
      <td><span class="codec">${escapeHTML(codecLabel(video.codec))}</span></td>
      <td class="num">${formatBitrate(videoBitrate(video)) || "—"}</td>
      <td><span class="verdict ${verdict.tone}" title="${escapeHTML(video.outputGrewNote || "")}"><i class="dot ${verdict.tone}"></i>${verdict.label}</span></td>
      <td class="num">${afterCell(video, result)}</td>
    </tr>
  `;
}

function patchLibraryStatus() {
  const status = jobStatusByPath();
  for (const row of document.querySelectorAll("tr.vrow[data-path]")) {
    if (row.dataset.jobStatus === (status.get(row.dataset.path) || "")) continue;
    const video = state.videos.find((item) => item.path === row.dataset.path);
    if (video) row.outerHTML = videoRow(video, status);
  }
}

function focusedVideo() {
  return state.videos.find((video) => video.path === state.focusPath) || null;
}

function inspector() {
  const video = focusedVideo();
  if (!video) return `<aside class="inspector"><p class="note">Select a video to see its details.</p></aside>`;
  const result = analysis(video);
  const verdict = VERDICTS[result.verdict];
  const checked = state.selected.has(video.path);
  const path = escapeHTML(video.path);
  return `
    <aside class="inspector" data-inspector="${path}">
      <section>
        <button class="poster" data-action="preview" data-path="${path}" aria-label="Preview ${escapeHTML(video.name)}">
          <img src="${thumbnailURL(video.path)}" alt="" />
          <span class="play">${icons.play}</span>
        </button>
        <h2>${escapeHTML(video.name)}</h2>
        <p class="faint">${escapeHTML(folderLabel(video.directory))}</p>
        <div class="acts">
          <button class="btn" data-action="preview" data-path="${path}">${icons.play} Preview</button>
          <button class="btn ${checked ? "on" : ""}" data-action="toggle-select" data-path="${path}">${checked ? `${icons.check} Selected` : "Select"}</button>
        </div>
      </section>
      <section>
        <div class="callout ${verdict.tone}">
          <div class="callout-head">
            <span class="verdict ${verdict.tone}"><i class="dot ${verdict.tone}"></i>${verdict.label}</span>
            <b>${formatBytes(video.size)}${result.estimate ? ` → ~${formatBytes(result.estimate)}` : ""}</b>
          </div>
          <p>${verdictReason(video, result)}</p>
        </div>
      </section>
      <div class="media-info" data-media-info="${path}">${mediaInfoCache.has(video.path) && !(mediaInfoCache.get(video.path) instanceof Promise) ? mediaInfoHTML(mediaInfoCache.get(video.path)) : `<p class="note">Reading file details…</p>`}</div>
    </aside>
  `;
}

function selectionBar() {
  const videos = selectedVideos();
  const total = videos.reduce((sum, video) => sum + video.size, 0);
  const after = videos.reduce((sum, video) => sum + (analysis(video).estimate ?? video.size), 0);
  return `
    <div class="selbar">
      <b>${state.selected.size.toLocaleString()} selected</b>
      <span class="muted">${formatBytes(total)} → ~${formatBytes(after)}</span>
      <span class="sep"></span>
      <button class="btn ghost" data-action="clear-selection">Clear</button>
      <button class="btn primary" data-action="open-encode">Encode ${state.selected.size.toLocaleString()} video${state.selected.size === 1 ? "" : "s"}</button>
    </div>
  `;
}

function syncSelectAll() {
  const selectAll = document.querySelector('[data-action="select-all"]');
  if (!selectAll) return;
  const visible = sortedVideos();
  const selectedVisible = visible.filter((video) => state.selected.has(video.path)).length;
  selectAll.checked = visible.length > 0 && selectedVisible === visible.length;
  selectAll.indeterminate = selectedVisible > 0 && selectedVisible < visible.length;
}

function updateSelectionUI() {
  document.querySelectorAll('[data-action="select-video"]').forEach((input) => {
    const selected = state.selected.has(input.dataset.path);
    input.checked = selected;
    input.closest(".vrow")?.classList.toggle("selected", selected);
  });
  syncSelectAll();
  const existing = document.querySelector(".selbar");
  if (state.selected.size) {
    if (existing) existing.outerHTML = selectionBar();
    else document.querySelector(".main")?.insertAdjacentHTML("beforeend", selectionBar());
  } else {
    existing?.remove();
  }
  patchInspector();
}

function patchInspector() {
  const panel = document.querySelector(".inspector");
  if (!panel) return;
  const scroll = panel.scrollTop;
  panel.outerHTML = inspector();
  const fresh = document.querySelector(".inspector");
  if (fresh) fresh.scrollTop = scroll;
  const video = focusedVideo();
  if (video) fillMediaInfo(video.path);
}

function focusVideo(path) {
  state.focusPath = path;
  document.querySelectorAll(".vrow.focus").forEach((row) => row.classList.remove("focus"));
  document.querySelectorAll(".vrow").forEach((row) => {
    if (row.dataset.path === path) row.classList.add("focus");
  });
  const panel = document.querySelector(".inspector");
  if (panel) panel.scrollTop = 0;
  patchInspector();
}

function emptyLibrary() {
  const filtered = state.videos.length > 0;
  return `
    <div class="empty">
      <h2>${filtered ? "No videos match these filters." : "No videos found in this folder."}</h2>
      <p>${filtered ? "Clear the search or the filters to see more." : "Squeeze reads and writes files on this machine only."}</p>
      ${filtered ? `<button class="btn" data-action="clear-filters">Reset filters</button>` : `<button class="btn primary" data-action="open-folder">${icons.folder} Browse inside the media root</button>`}
    </div>
  `;
}

function scanSkeleton() {
  return `<div class="table-scroll"><div class="skeleton">${Array.from({ length: 8 }, () => `<div><i></i><span></span><span></span></div>`).join("")}</div></div>`;
}

function libraryLoadMore(shown, total) {
  if (shown >= total) return "";
  return `
    <div class="load-more" data-library-sentinel>
      <small>Showing ${shown.toLocaleString()} of ${total.toLocaleString()} videos</small>
      <button class="btn" data-action="load-more-videos">Load ${Math.min(LIBRARY_PAGE_SIZE, total - shown)} more</button>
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
    { root: document.querySelector(".table-scroll"), rootMargin: "600px 0px" },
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
  container.insertAdjacentHTML("beforeend", videoRows(videos.slice(start, end)));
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

function recentFolderPicker() {
  if (!state.recentFolders.length) return "";
  return `
    <label class="field">
      <span>Switch to a recent library</span>
      <select id="recentFolder" ${rootChangeLocked() ? "disabled" : ""}>
        ${state.recentFolders
          .map(
            (folder) => `
              <option value="${folder.id}" ${folder.active ? "selected" : ""} ${folder.status === "missing" ? "disabled" : ""}>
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
    <div class="panel root-chooser">
      <h2>Choose your media folder</h2>
      <p>Paste an absolute Linux or Windows path. Under WSL, paths such as <code>C:\\Users\\you\\Videos</code> are translated automatically.</p>
      ${recentFolderPicker()}
      ${rootPathEntry("root-path")}
      <div class="divider"><span>or</span></div>
      <button class="btn" data-action="pick-root" ${state.picking ? "disabled" : ""}>
        ${icons.folder} ${state.picking ? "Folder browser is open…" : "Use the system folder browser"}
      </button>
    </div>
  `;
}

function rootPathEntry(id, add = false) {
  return `
    <div class="path-entry">
      <label class="field" for="${id}"><span>${add ? "Add a folder by path" : "Media folder path"}</span></label>
      <div>
        <input id="${id}" data-root-input value="${escapeHTML(state.rootInput)}" placeholder="/mnt/c/Users/you/Videos" autocomplete="off" spellcheck="false" ${add && rootChangeLocked() ? "disabled" : ""} />
        <button class="btn primary" data-action="set-root" ${state.settingRoot || (add && rootChangeLocked()) ? "disabled" : ""}>
          ${state.settingRoot ? `<span class="spinner"></span> Checking…` : add ? "Add folder" : "Open folder"}
        </button>
      </div>
      <small class="faint">Examples: <code>/home/you/Videos</code>, <code>/mnt/d/Media</code>, or <code>D:\\Media</code></small>
    </div>
  `;
}

function folderDialog() {
  const parts = state.folder.path === "." ? [] : state.folder.path.split("/");
  return `
    <div class="modal-backdrop" data-action="close-folder">
      <section class="modal folder-modal" role="dialog" aria-modal="true" aria-labelledby="folder-title">
        <header>
          <h2 id="folder-title">Scan a folder</h2>
          <button class="icon-btn" data-action="close-folder" aria-label="Close">×</button>
        </header>
        <p class="muted">Squeeze can only see folders beneath <b>${escapeHTML(libraryRoots().length > 1 ? state.health.rootName : state.health?.root || "the configured root")}</b>.</p>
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
              ? `<button class="folder-row" data-folder="${escapeHTML(state.folder.parent)}">${icons.folder}<span><strong>Go up</strong><small>${escapeHTML(state.folder.parent)}</small></span>${icons.chevron}</button>`
              : ""
          }
          ${
            state.folder.folders.length
              ? state.folder.folders
                  .map(
                    (folder) => `
                    <button class="folder-row" data-folder="${escapeHTML(folder.path)}">
                      ${icons.folder}<span><strong>${escapeHTML(folder.name)}</strong><small>${escapeHTML(folder.path)}</small></span>${icons.chevron}
                    </button>`,
                  )
                  .join("")
              : `<p class="note">No subfolders here. You can still choose this folder.</p>`
          }
        </div>
        <footer>
          <button class="btn ghost" data-action="close-folder">Cancel</button>
          <button class="btn primary" data-action="choose-current">Scan this folder</button>
        </footer>
      </section>
    </div>
  `;
}

function problemsDialog() {
  const problems = state.scanProblems;
  return `
    <div class="modal-backdrop" data-action="close-problems">
      <section class="modal" role="dialog" aria-modal="true" aria-labelledby="problems-title">
        <header>
          <h2 id="problems-title">${problems.length.toLocaleString()} file${problems.length === 1 ? "" : "s"} could not be read</h2>
          <button class="icon-btn" data-action="close-problems" aria-label="Close">×</button>
        </header>
        <p class="muted">Squeeze leaves these files out of the library and tries them again on the next scan.</p>
        <div class="root-list problem-list">
          ${problems
            .map(
              (problem) => `
              <div class="root-row">
                <span><strong>${escapeHTML(problem.path)}</strong><small class="faint">${escapeHTML(problem.reason)}</small></span>
              </div>`,
            )
            .join("")}
        </div>
        <footer>
          <button class="btn ghost" data-action="close-problems">Close</button>
        </footer>
      </section>
    </div>
  `;
}

function rootPathDialog() {
  const roots = libraryRoots();
  const locked = rootChangeLocked();
  return `
    <div class="modal-backdrop" data-action="close-root-dialog">
      <section class="modal root-modal" role="dialog" aria-modal="true" aria-labelledby="root-title">
        <header>
          <h2 id="root-title">Media folders</h2>
          <button class="icon-btn" data-action="close-root-dialog" aria-label="Close">×</button>
        </header>
        <p class="muted">Squeeze only exposes these folders and the folders inside them to the web page.</p>
        ${locked ? `<p class="note">Folders can't change while a job is queued, running or paused.</p>` : ""}
        <div class="root-list">
          ${roots
            .map(
              (root) => `
              <div class="root-row">
                ${icons.folder}
                <span><strong>${escapeHTML(root.name)}</strong><small class="faint">${escapeHTML(root.path)}</small></span>
                ${roots.length > 1 ? `<button class="btn ghost" data-action="remove-root" data-path="${escapeHTML(root.path)}" ${locked || state.settingRoot ? "disabled" : ""}>Remove</button>` : ""}
              </div>`,
            )
            .join("")}
        </div>
        ${rootPathEntry("root-path-dialog", true)}
        <button class="btn wide" data-action="pick-root" data-add="1" ${locked || state.picking ? "disabled" : ""}>${icons.folder} ${state.picking ? "Folder browser is open…" : "Add with the system folder browser"}</button>
        ${recentFolderPicker()}
      </section>
    </div>
  `;
}

function encodeSheet() {
  const videos = encodableVideos().sort((a, b) => b.size - a.size);
  const count = videos.length;
  const skipped = state.selected.size - count;
  const total = videos.reduce((sum, video) => sum + video.size, 0);
  const after = videos.reduce((sum, video) => sum + (analysis(video).estimate ?? video.size), 0);
  const encoder = selectedEncoder();
  const parallel = state.settings.mode === "parallel";
  return `
    <div class="scrim" data-action="close-encode"></div>
    <section class="sheet" role="dialog" aria-modal="true" aria-labelledby="encode-title">
      <header>
        <h2 id="encode-title">Encode ${count.toLocaleString()} video${count === 1 ? "" : "s"}</h2>
        <span class="faint">${formatBytes(total)}${skipped ? ` · ${skipped.toLocaleString()} skipped: already queued or in review` : ""}</span>
        <button class="icon-btn" data-action="close-encode" aria-label="Close">×</button>
      </header>
      <div class="sheet-body">
        <section>
          <h3>Preset</h3>
          <div class="presets">${RECIPES.map((recipe) => recipeButton(recipe, videos, total)).join("")}</div>
        </section>
        <section>
          <h3>Settings</h3>
          <div class="fields">
            <label class="field">
              <span>Encoder</span>
              ${encoderSelect()}
            </label>
            <label class="field">
              <span>${encoder.hardware ? "Quality level" : "Quality (CRF)"} · lower is better</span>
              <div class="range"><input type="range" id="crf" min="16" max="32" value="${state.settings.crf}" /><output id="crf-output">${state.settings.crf}</output></div>
            </label>
            <label class="field">
              <span>Speed preset</span>
              <select id="preset">
                ${["veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow"]
                  .map((value) => `<option ${state.settings.preset === value ? "selected" : ""}>${value}</option>`)
                  .join("")}
              </select>
            </label>
            <label class="field">
              <span>Max height</span>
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
            ${selectField("audio", "Audio", [["aac", "AAC encode"], ["copy", "Copy source"], ["none", "Remove audio"]])}
            <label class="field"><span>AAC bitrate</span><div class="suffix"><input id="audioBitrate" type="number" min="48" max="512" value="${state.settings.audioBitrate}" /><i>kb/s</i></div></label>
            ${selectField("container", "Container", [["mp4", "MP4"], ["mkv", "Matroska (MKV)"]])}
            <label class="field"><span>Filename postfix</span><input id="postfix" value="${escapeHTML(state.settings.postfix)}" /></label>
          </div>
          ${encoderNote(encoder)}
        </section>
        <section>
          <h3>Run</h3>
          <div class="run-row">
            <div class="seg" role="radiogroup" aria-label="Execution">
              <label class="${parallel ? "" : "on"}"><input type="radio" name="mode" value="sequential" ${parallel ? "" : "checked"} />One at a time</label>
              <label class="${parallel ? "on" : ""}"><input type="radio" name="mode" value="parallel" ${parallel ? "checked" : ""} />In parallel</label>
            </div>
            <label class="inline ${parallel ? "" : "disabled"}">Encodes at once <input id="parallelism" type="number" min="2" max="8" value="${state.settings.parallelism}" ${parallel ? "" : "disabled"} /></label>
          </div>
          <p class="faint">Originals stay untouched until you approve each result in Review.</p>
        </section>
        <section>
          <div class="sec-head"><h3>Estimate</h3><span class="faint">rough, from bits per pixel</span></div>
          <div class="est-list">
            ${videos.slice(0, 6).map(estimateRow).join("")}
            ${count > 6 ? `<div class="est-more">and ${(count - 6).toLocaleString()} more</div>` : ""}
          </div>
          ${sampleEstimate(videos[0], count)}
        </section>
      </div>
      <footer>
        <span class="sum"><b>${formatBytes(total)} → ~${formatBytes(after)}</b></span>
        <button class="btn ghost" data-action="close-encode">Cancel</button>
        <button class="btn primary" data-action="start-job" ${count ? "" : "disabled"}>Add to queue</button>
      </footer>
    </section>
  `;
}

function estimateRow(video) {
  const result = analysis(video);
  const grows = result.estimate && result.estimate >= video.size;
  return `
    <div class="est-row">
      <img class="thumb" src="${thumbnailURL(video.path)}" alt="" loading="lazy" />
      <div><strong title="${escapeHTML(video.name)}">${escapeHTML(video.name)}</strong><small>${resolutionLabel(video.width, video.height)} ${escapeHTML(codecLabel(video.codec))} · ${formatBitrate(videoBitrate(video))}</small></div>
      <span class="num">${formatBytes(video.size)}</span>
      <span class="num">${
        result.estimate
          ? `<b class="${grows ? "warn" : ""}">~${formatBytes(result.estimate)}</b><small class="${grows ? "warn" : ""}">${grows ? "will grow" : `−${Math.round(result.saving * 100)}%`}</small>`
          : "—"
      }</span>
    </div>
  `;
}

function sampleEstimate(representative, count) {
  if (!representative) return "";
  const estimate = state.estimate?.path === representative.path ? state.estimate : null;
  return `
    <div class="sample">
      <div class="sample-head">
        <span>${estimate ? "Measured" : "Measure"} <b title="${escapeHTML(representative.name)}">${escapeHTML(representative.name)}</b>${count > 1 ? " (largest selected)" : ""} with three short samples</span>
        <button class="btn" data-action="estimate" ${state.estimating ? "disabled" : ""}>
          ${state.estimating ? `<span class="spinner"></span> Encoding samples…` : estimate ? "Measure again" : "Measure with samples"}
        </button>
      </div>
      ${
        estimate
          ? `
            <dl class="kv estimate-result">
              <div><dt>Projected output</dt><dd>${formatBytes(estimate.projectedBytes)} <span class="faint">(${formatBytes(estimate.lowerBytes)}–${formatBytes(estimate.upperBytes)})</span></dd></div>
              <div><dt>Saving</dt><dd class="${estimate.savedBytes < 0 ? "warn" : "good"}">${estimate.savedBytes < 0 ? "+" : "−"}${formatBytes(Math.abs(estimate.savedBytes))} · ${formatPercent(estimate.savedPercent)}</dd></div>
              <div><dt>Encode time</dt><dd>about ${formatDuration(estimate.estimatedSeconds)} · ${estimate.encodingSpeed.toFixed(2)}×</dd></div>
            </dl>
            <small class="faint">${estimate.cached ? "Cached" : "Measured now"} from ${estimate.sampleCount} sample${estimate.sampleCount === 1 ? "" : "s"} (${formatDuration(estimate.totalSampleSeconds)} total) at ${estimate.samplePositions.map(formatDuration).join(", ")}.</small>`
          : ""
      }
    </div>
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
  return encoderFor(state.settings);
}

function encoderSelect() {
  const options = encoderOptions();
  const software = options.filter((encoder) => !encoder.hardware);
  const hardware = options.filter((encoder) => encoder.hardware);
  const optionMarkup = (encoder) =>
    `<option value="${escapeHTML(encoder.id)}" ${encoder.id === state.settings.videoEncoder ? "selected" : ""}>${escapeHTML(encoder.label)} (${encoder.vendor})</option>`;
  return `
    <select id="videoEncoder">
      ${software.length ? `<optgroup label="Software · CPU">${software.map(optionMarkup).join("")}</optgroup>` : ""}
      ${hardware.length ? `<optgroup label="Hardware · GPU">${hardware.map(optionMarkup).join("")}</optgroup>` : ""}
    </select>
  `;
}

function encoderNote(encoder) {
  const notes = [escapeHTML(encoder.description || "")];
  if (encoder.hardware) notes.push(`Needs a compatible ${escapeHTML(encoder.vendor)} GPU and driver.`);
  else if (encoder.codec.includes("H.265")) notes.push("HEVC files are smaller, but browser playback support varies.");
  return `<p class="faint note-line">${notes.filter(Boolean).join(" ")}</p>`;
}

function recipeButton([key, title, crf, preset], videos, total) {
  const active = state.settings.crf === crf && state.settings.preset === preset;
  const settings = { ...state.settings, crf, preset };
  const after = videos.reduce((sum, video) => sum + (estimateOutput(video, settings) ?? video.size), 0);
  const saving = total ? Math.round((1 - after / total) * 100) : 0;
  return `
    <button class="preset ${active ? "on" : ""}" data-recipe="${key}" data-crf="${crf}" data-preset="${preset}">
      <strong>${title}</strong>
      <small>CRF ${crf} · ${preset}</small>
      ${total ? `<em class="${saving < 0 ? "warn" : ""}">~${saving < 0 ? "+" : "−"}${Math.abs(saving)}%</em>` : ""}
    </button>
  `;
}

function selectField(id, label, options) {
  return `<label class="field"><span>${label}</span><select id="${id}">${options
    .map(([value, title]) => `<option value="${value}" ${state.settings[id] === value ? "selected" : ""}>${title}</option>`)
    .join("")}</select></label>`;
}

function queueView() {
  const jobs = queueJobs();
  const running = runningTasks();
  const reviews = pendingReviewTasks().length;
  const left = activeJobs().reduce(
    (sum, job) => sum + job.tasks.filter((task) => task.state === "queued" || task.state === "running").length,
    0,
  );
  return `
    <header class="topbar">
      <h1 class="title">Queue</h1>
      <span class="faint">${left ? `${left} file${left === 1 ? "" : "s"} left` : "Nothing running"}</span>
    </header>
    <div class="page-scroll">
      ${
        running.length
          ? `<section class="block"><h2 class="block-title">Now encoding</h2>${running.map(({ task, job }) => nowCard(task, job)).join("")}</section>`
          : ""
      }
      ${
        jobs.length
          ? `<section class="block"><h2 class="block-title">Jobs</h2>${jobs.map(jobCard).join("")}</section>`
          : `<div class="empty"><h2>No active jobs.</h2><p>${reviews ? `${reviews} finished video${reviews === 1 ? " is" : "s are"} waiting for review.` : "Select videos in the library and encode them."}</p><button class="btn primary" data-view="${reviews ? "review" : "library"}">${reviews ? "Open Review" : "Open Library"}</button></div>`
      }
    </div>
  `;
}

function nowCard(task, job) {
  const percent = Math.round(task.progress * 100);
  return `
    <article class="now" data-now-task="${task.id}">
      <img class="thumb" src="${thumbnailURL(task.inputPath)}" alt="" />
      <div>
        <h3>${escapeHTML(task.name)}</h3>
        <p class="faint">${escapeHTML(folderLabel(directoryOf(task.inputPath)))} · ${escapeHTML(encoderFor(job.settings).label)} · quality ${job.settings.crf}</p>
        <div class="big"><b data-now-percent>${percent}%</b><span data-now-left>${taskRemaining(task)}</span></div>
        <div class="bar"><i data-now-bar style="width:${percent}%"></i></div>
        <dl class="stats">
          <div><dt>Speed</dt><dd data-now-speed>${escapeHTML(task.speed || "—")}</dd></div>
          <div><dt>Source</dt><dd>${formatBytes(task.inputBytes)}</dd></div>
          <div><dt>Length</dt><dd>${formatDuration(task.duration)}</dd></div>
          <div><dt>Preset</dt><dd>${escapeHTML(job.settings.preset)}${job.settings.maxHeight ? ` · ${job.settings.maxHeight}p max` : ""}</dd></div>
        </dl>
      </div>
    </article>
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
    <article class="job" data-job-card="${job.id}">
      <header>
        <span class="state ${job.status}"><i></i>${job.status.replaceAll("_", " ")}</span>
        <span><b>${finished} / ${job.tasks.length}</b> files</span>
        <span class="faint">${job.settings.mode === "parallel" ? `${job.settings.parallelism} at a time` : "one at a time"} · ${escapeHTML(encoderFor(job.settings).label)} · CRF ${job.settings.crf}</span>
        <span>${job.totalOutputBytes ? `<b class="good">${formatBytes(job.savedBytes)}</b> saved` : ""}</span>
        ${jobControls(job)}
      </header>
      <div class="bar overall-progress"><i style="width:${progress}%"></i></div>
      <div class="tasks">
        ${visibleTasks.map((task) => taskRow(task, job)).join("")}
      </div>
      ${
        job.status.startsWith("completed")
          ? `<footer><span>${job.status === "completed" ? "Finished" : "Finished with errors"}</span>${hasPendingReviews ? `<button class="btn" data-view="review">Open Review</button>` : ""}</footer>`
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
    <div class="job-actions">
      ${
        active
          ? `<label class="inline" title="Encodes at once">At once <input type="number" min="1" max="8" value="${job.settings.parallelism}" data-job-concurrency="${job.id}" /></label>`
          : ""
      }
      ${
        job.status === "paused"
          ? `<button class="btn" data-action="resume-job" data-job="${job.id}" ${hasQueued ? "" : "disabled"}>Resume</button>`
          : ["queued", "running"].includes(job.status)
            ? `<button class="btn" data-action="stop-after-current" data-job="${job.id}">Pause after current</button>
               <button class="btn" data-action="pause-job" data-job="${job.id}">Pause now</button>`
            : ""
      }
      ${retryable ? `<button class="btn" data-action="retry-job" data-job="${job.id}">Retry unfinished</button>` : ""}
      ${
        active
          ? `<button class="btn danger" data-action="cancel-job" data-job="${job.id}">Cancel job</button>`
          : `<button class="btn ghost" data-action="clear-job" data-job="${job.id}">Clear</button>`
      }
    </div>
  `;
}

function taskRow(task, job) {
  const displayState = task.rejected ? "compressed copy rejected" : task.speed || task.state;
  const retryable = ["failed", "interrupted", "cancelled"].includes(task.state);
  const cancellable = ["queued", "running", "interrupted"].includes(task.state);
  const problem = task.outputGrew
    ? "The output grew past the original. Try a lower max height or skip this file."
    : task.error;
  return `
    <div class="task ${task.state} ${task.outputGrew || task.state === "failed" ? "problem" : ""}" data-task-row="${task.id}">
      <img class="thumb" src="${thumbnailURL(task.inputPath)}" alt="" loading="lazy" />
      <div class="task-main">
        <div class="task-line"><strong>${escapeHTML(task.name)}</strong><span class="task-state">${escapeHTML(displayState)}</span></div>
        ${task.state === "running" ? `<div class="bar task-progress"><i style="width:${task.progress * 100}%"></i></div>` : ""}
        ${problem ? `<p class="task-error">${escapeHTML(problem)}</p>` : ""}
      </div>
      <div class="task-size num">
        <strong>${task.outputBytes ? formatBytes(task.outputBytes) : task.state === "running" ? `${Math.round(task.progress * 100)}%` : formatBytes(task.inputBytes)}</strong>
        <small class="${!task.outputBytes ? "faint" : task.savedPercent < 0 ? "warn" : "good"}">${task.outputBytes ? `${task.savedPercent >= 0 ? "−" : "+"}${formatPercent(task.savedPercent)}` : task.state === "running" ? `of ${formatBytes(task.inputBytes)}` : ""}</small>
      </div>
      <div class="task-controls">
        ${
          task.state === "queued"
            ? `<button data-action="reorder-task" data-direction="up" data-job="${job.id}" data-task="${task.id}" title="Move up" aria-label="Move up">↑</button>
               <button data-action="reorder-task" data-direction="down" data-job="${job.id}" data-task="${task.id}" title="Move down" aria-label="Move down">↓</button>`
            : ""
        }
        ${retryable ? `<button data-action="retry-task" data-job="${job.id}" data-task="${task.id}" title="Retry" aria-label="Retry">↻</button>` : ""}
        ${cancellable ? `<button data-action="cancel-task" data-job="${job.id}" data-task="${task.id}" title="Cancel" aria-label="Cancel">×</button>` : ""}
      </div>
    </div>
  `;
}

function reviewView() {
  const tasks = pendingReviewTasks();
  const history = reviewHistoryTasks();
  const toFree = tasks.reduce((sum, task) => sum + Math.max(0, task.savedBytes), 0);
  const historyTab = state.reviewTab === "history";
  return `
    <header class="topbar">
      <h1 class="title">Review</h1>
      <div class="seg tabs">
        <button class="${historyTab ? "" : "on"}" data-action="review-tab" data-tab="waiting">Waiting <em>${tasks.length}</em></button>
        <button class="${historyTab ? "on" : ""}" data-action="review-tab" data-tab="history">History <em>${history.length}</em></button>
      </div>
      ${historyTab ? "" : `<span class="faint">${formatBytes(toFree)} to free</span>`}
      <label class="inline push" title="What Approve and Reject do with the removed file">
        Removed files
        <select id="cleanupMode" ${state.savingCleanupMode ? "disabled" : ""}>
          <option value="recovery" ${state.cleanupMode === "recovery" ? "selected" : ""}>go to the recovery folder</option>
          <option value="permanent" ${state.cleanupMode === "permanent" ? "selected" : ""}>are deleted permanently</option>
        </select>
      </label>
    </header>
    ${historyTab ? reviewHistoryPage(tasks, history) : reviewWaiting(tasks, history)}
  `;
}

function reviewWaiting(tasks, history) {
  if (!tasks.length) {
    return `
      <div class="empty">
        <h2>${history.length ? "Everything is reviewed." : "Nothing to compare yet."}</h2>
        <p>${history.length ? "Past decisions, with Undo where it is still possible, are in History." : "Finished encodes show up here with both versions ready to compare."}</p>
        <button class="btn" data-action="review-tab" data-tab="history" ${history.length ? "" : "hidden"}>Open History</button>
        ${history.length ? "" : `<button class="btn primary" data-view="queue">Open Queue</button>`}
      </div>`;
  }
  return `
    <div class="review">
      <div class="review-list">${tasks.map(reviewItem).join("")}</div>
      <section class="review-main">${state.compare ? reviewStage(state.compare) : ""}</section>
    </div>
  `;
}

function reviewItem(task) {
  const active = state.compare && state.compare.id === task.id && state.compare.jobId === task.jobId;
  const grew = task.savedBytes < 0;
  return `
    <button class="ritem ${active ? "on" : ""}" data-action="focus-review" data-job="${task.jobId}" data-task="${task.id}">
      <img class="thumb" src="${thumbnailURL(task.outputPath)}" alt="" loading="lazy" />
      <span>
        <strong title="${escapeHTML(task.name)}">${escapeHTML(task.name)}</strong>
        <small>${formatBytes(task.inputBytes)} → ${formatBytes(task.outputBytes)}</small>
        <em class="${grew ? "warn" : "good"}">${grew ? "+" : "−"}${formatPercent(task.savedPercent)}</em>
      </span>
    </button>
  `;
}

function reviewStage(task) {
  const wipe = state.compareMode !== "side";
  const permanent = state.cleanupMode === "permanent";
  const job = `data-job="${task.jobId}" data-task="${task.id}"`;
  return `
    <div class="stage-head">
      <h2 title="${escapeHTML(task.outputPath)}">${escapeHTML(task.name)}</h2>
      <span class="faint">${escapeHTML(folderLabel(directoryOf(task.inputPath)))}</span>
      <div class="seg">
        <button class="${wipe ? "on" : ""}" data-action="compare-mode" data-mode="wipe">Wipe</button>
        <button class="${wipe ? "" : "on"}" data-action="compare-mode" data-mode="side">Side by side</button>
      </div>
    </div>
    ${
      wipe
        ? `
          <div class="wipe" style="--wipe:50%">
            <video data-compare-video data-playback-video preload="metadata" src="${mediaURL(task.inputPath)}"></video>
            <video class="wipe-top" data-compare-video data-playback-video preload="metadata" muted src="${mediaURL(task.outputPath)}"></video>
            <span class="tag left">Original · ${formatBytes(task.inputBytes)}</span>
            <span class="tag right">Compressed · ${formatBytes(task.outputBytes)}</span>
            <span class="wipe-line"><b>⇔</b></span>
            <input type="range" class="wipe-range" id="wipe" min="0" max="100" step="0.1" value="50" aria-label="Wipe position" />
          </div>`
        : `
          <div class="side">
            ${videoPane("Original", task.inputPath, formatBytes(task.inputBytes))}
            ${videoPane("Compressed", task.outputPath, formatBytes(task.outputBytes))}
          </div>`
    }
    <div class="transport">
      <button class="icon-btn" data-action="sync-play" aria-label="Play both">${icons.play}</button>
      <span class="mono" data-compare-time>0:00 / ${formatDuration(task.duration)}</span>
      <input type="range" id="compare-seek" min="0" max="1000" value="0" aria-label="Seek both videos" />
      <span class="speed">
        <button class="icon-btn" data-action="playback-slower" aria-label="Slower">−</button>
        <output id="playback-rate">${Number(selectedPlaybackRate.toFixed(2))}×</output>
        <button class="icon-btn" data-action="playback-faster" aria-label="Faster">+</button>
      </span>
      ${wipe ? `<span class="faint">Synced</span>` : `<label class="check"><input type="checkbox" id="sync-seek" checked /> Synced</label>`}
    </div>
    <div class="diff" data-diff>
      <span class="h"></span><span class="h">Original</span><span class="h">Compressed</span>
      <span class="k">Size</span><span>${formatBytes(task.inputBytes)}</span><span class="${task.savedBytes < 0 ? "warn" : "good"}">${formatBytes(task.outputBytes)} · ${task.savedBytes < 0 ? "+" : "−"}${formatPercent(task.savedPercent)}</span>
      ${["Video", "Format", "Audio"].map((label) => `<span class="k">${label}</span><span data-diff-in="${label}">…</span><span data-diff-out="${label}">…</span>`).join("")}
    </div>
    <div class="decide">
      <span class="faint keys">J / K next and previous · A approve · B keep both · R reject</span>
      <button class="btn danger" data-action="reject-compressed" ${job} ${task.originalDeleted ? "disabled" : ""}>Reject · ${permanent ? "delete" : "recycle"} compressed <kbd>R</kbd></button>
      <button class="btn" data-action="keep-both" ${job}>Keep both <kbd>B</kbd></button>
      <button class="btn primary" data-action="delete-original" ${job} ${task.originalDeleted ? "disabled" : ""}>${task.originalDeleted ? "Original removed" : `Approve · ${permanent ? "delete" : "recycle"} original`} <kbd>A</kbd></button>
    </div>
  `;
}

function videoPane(label, path, size) {
  return `
    <div class="pane">
      <div class="pane-label"><span>${label}</span><b>${size}</b></div>
      <video controls preload="metadata" data-playback-video data-compare-video src="${mediaURL(path)}"></video>
    </div>
  `;
}

function mediaSummary(info) {
  const video = info.streams.find((stream) => stream.type === "video");
  const audio = info.streams.find((stream) => stream.type === "audio");
  return {
    Video: video ? [codecLabel(video.codec), video.profile, video.bitrate ? formatBitrate(video.bitrate) : info.bitrate ? `${formatBitrate(info.bitrate)} overall` : "—"].filter(Boolean).join(" · ") : "none",
    Format: video ? [`${video.width}×${video.height}`, video.fps && `${Number(video.fps.toFixed(2))} fps`, video.bitDepth && `${video.bitDepth}-bit`].filter(Boolean).join(" · ") : "",
    Audio: audio ? [codecLabel(audio.codec), audio.channels && `${audio.channels} ch`, formatBitrate(audio.bitrate) || "—"].filter(Boolean).join(" · ") : "none",
  };
}

async function fillReviewDiff(task) {
  const [input, output] = await Promise.all([fetchMediaInfo(task.inputPath), fetchMediaInfo(task.outputPath)]);
  if (state.compare?.id !== task.id || state.compare.jobId !== task.jobId) return;
  for (const [info, attribute] of [[input, "diffIn"], [output, "diffOut"]]) {
    const summary = info instanceof Error ? null : mediaSummary(info);
    document.querySelectorAll(`[data-diff] [data-${attribute === "diffIn" ? "diff-in" : "diff-out"}]`).forEach((cell) => {
      cell.textContent = summary ? summary[cell.dataset[attribute]] || "—" : "unreadable";
    });
  }
}

function reviewHistoryPage(pending, history) {
  return `
    <div class="page-scroll">
      ${cleanupSettingsPanel(pending, history)}
      ${history.length ? reviewHistory(history) : `<div class="empty"><h2>No decisions yet.</h2><p>Approve, Keep both and Reject decisions show up here.</p></div>`}
    </div>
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
    <section class="panel recovery">
      <div>
        <strong>Recovery folder · ${recoverable.length} file${recoverable.length === 1 ? "" : "s"} · ${formatBytes(recoverableBytes)}</strong>
        <small class="faint">${libraryRoots().length > 1 ? ".squeeze-trash/files inside each media folder" : escapeHTML(trashPath(state.health?.root || "Media root"))}</small>
      </div>
      <button class="btn danger" data-action="empty-recovery" ${canEmpty && !state.emptyingRecovery ? "" : "disabled"} title="${pending.length ? "Review every finished output first" : recoverable.length ? "Permanently delete all recoverable files" : "Recovery folder is empty"}">
        ${state.emptyingRecovery ? `<span class="spinner"></span> Cleaning…` : "Empty recovery folder"}
      </button>
      ${
        state.cleanupMode === "permanent"
          ? `<p class="warn">Permanent mode skips the recovery folder. Approve and Reject cannot be undone.</p>`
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
        <h2 class="block-title">Decisions</h2>
        <small class="faint">${history.length} decision${history.length === 1 ? "" : "s"} · ${formatBytes(totalFreed)} freed</small>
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
          ? `<button class="btn" data-action="undo-review" data-job="${task.jobId}" data-task="${task.id}">Undo & restore</button>`
          : `<span class="history-final">${permanentlyDeleted ? "Permanent" : "No undo needed"}</span>`
      }
    </article>
  `;
}

function previewDialog(video) {
  return `
    <div class="modal-backdrop compare-backdrop">
      <section class="modal preview-modal" role="dialog" aria-modal="true" aria-labelledby="preview-title">
        <header>
          <h2 id="preview-title">${escapeHTML(video.name)}</h2>
          <span class="speed">
            <button class="icon-btn" data-action="playback-slower" aria-label="Slower">−</button>
            <output id="playback-rate">1×</output>
            <button class="icon-btn" data-action="playback-faster" aria-label="Faster">+</button>
          </span>
          <button class="icon-btn" data-action="close-compare" aria-label="Close">×</button>
        </header>
        <div class="preview-body">
          <div class="preview-player">
            <video controls autoplay preload="metadata" data-playback-video src="${mediaURL(video.inputPath)}"></video>
            <small class="faint">${escapeHTML(video.inputPath)}</small>
          </div>
          <aside class="media-info" data-media-info="${escapeHTML(video.inputPath)}" aria-live="polite"><p class="note">Reading file details…</p></aside>
        </div>
      </section>
    </div>
  `;
}

function fetchMediaInfo(path) {
  const cached = mediaInfoCache.get(path);
  if (cached) return Promise.resolve(cached);
  const request = api(`/api/media-info?path=${encodeURIComponent(path)}`)
    .catch((error) => (error instanceof Error ? error : new Error(String(error))))
    .then((info) => {
      // Errors are not cached, so the next look tries again.
      if (info instanceof Error) mediaInfoCache.delete(path);
      else mediaInfoCache.set(path, info);
      return info;
    });
  mediaInfoCache.set(path, request);
  return request;
}

async function fillMediaInfo(path) {
  const info = await fetchMediaInfo(path);
  const html = info instanceof Error ? `<p class="note">${escapeHTML(info.message)}</p>` : mediaInfoHTML(info);
  document.querySelectorAll("[data-media-info]").forEach((panel) => {
    if (panel.dataset.mediaInfo === path) panel.innerHTML = html;
  });
}

function formatBitrate(bitsPerSecond) {
  if (!bitsPerSecond) return "";
  return bitsPerSecond >= 1_000_000
    ? `${(bitsPerSecond / 1_000_000).toFixed(bitsPerSecond >= 10_000_000 ? 0 : 1)} Mb/s`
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

function openProblemsDialog() {
  state.problemsDialog = true;
  render();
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

async function pickRoot(add = false) {
  if (state.picking) return;
  state.picking = true;
  render();
  try {
    const result = await api(`/api/folders/pick${add ? "?add=1" : ""}`, {
      method: "POST",
      body: JSON.stringify({}),
    });
    if (result.cancelled) return;
    await libraryChanged(result, null, add ? "Folder added" : "Media folder selected");
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.picking = false;
    render();
  }
}

async function setRootFromInput() {
  const input = document.querySelector("[data-root-input]");
  state.rootInput = input?.value.trim() || state.rootInput.trim();
  if (!state.rootInput) {
    toast("Enter a folder path", "bad");
    input?.focus();
    return;
  }
  // In the folders dialog the path joins the library; on first run it starts one.
  const adding = state.rootDialog && state.health?.rootSelected;
  const paths = adding ? [...libraryRoots().map((root) => root.path), state.rootInput] : [state.rootInput];
  await applyLibrary(paths, null, adding ? "Folder added" : "Media folder selected");
}

async function applyLibrary(paths, recentFolder, message) {
  if (state.settingRoot) return;
  state.settingRoot = true;
  render();
  try {
    const result = await api("/api/root", {
      method: "POST",
      body: JSON.stringify({ paths }),
    });
    await libraryChanged(result, recentFolder, message || "Media folder selected");
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    state.settingRoot = false;
    render();
  }
}

async function libraryChanged(health, recentFolder, message) {
  const keepDialog = state.rootDialog && message !== "Media folder selected";
  state.health = health;
  state.rootInput = "";
  state.rootDialog = keepDialog;
  state.chosenFolder = recentFolder?.scanPath || ".";
  state.recursive = recentFolder?.recursive ?? true;
  state.folderPrefix = "";
  state.focusPath = "";
  state.videos = [];
  state.selected.clear();
  state.folder = await api(`/api/folders?path=${encodeURIComponent(state.chosenFolder)}`);
  toast(`${message}: ${health.rootName}`);
  await scan();
  await loadJobs(false);
  await loadCleanupSettings();
  await loadRecentFolders();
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
    state.scanProblems = result.problems || [];
    saveLibraryCache();
    await loadRecentFolders();
    const problems = state.scanProblems.length;
    if (problems) toast(`${problems} file${problems === 1 ? "" : "s"} could not be read`, "bad", { label: "Details", run: openProblemsDialog });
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
  if (startingJob) return;
  readSettings();
  const status = jobStatusByPath();
  const paths = [...state.selected].filter((path) => !status.has(path));
  const skipped = state.selected.size - paths.length;
  const skippedNote = skipped ? `${skipped.toLocaleString()} skipped: already queued or in review` : "";
  if (!paths.length) {
    toast(skippedNote || "Select at least one video", "bad");
    return;
  }
  startingJob = true;
  try {
    const job = await api("/api/jobs", {
      method: "POST",
      body: JSON.stringify({ paths, settings: state.settings }),
    });
    state.jobs.unshift(job);
    state.selected.clear();
    state.encodeOpen = false;
    state.view = "queue";
    toast(skippedNote ? `Compression job started · ${skippedNote}` : "Compression job started");
    render();
    pollJobs();
  } catch (error) {
    toast(error.message, "bad");
  } finally {
    startingJob = false;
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
    if (card) card.querySelector(".overall-progress i").style.width = `${jobProgress(job)}%`;
    for (const task of job.tasks) {
      if (task.state !== "running") continue;
      const percent = Math.round(task.progress * 100);
      const now = document.querySelector(`[data-now-task="${task.id}"]`);
      if (now) {
        now.querySelector("[data-now-percent]").textContent = `${percent}%`;
        now.querySelector("[data-now-left]").textContent = taskRemaining(task);
        now.querySelector("[data-now-bar]").style.width = `${task.progress * 100}%`;
        now.querySelector("[data-now-speed]").textContent = task.speed || "—";
      }
      const row = card?.querySelector(`[data-task-row="${task.id}"]`);
      if (!row) continue;
      const bar = row.querySelector(".task-progress i");
      if (bar) bar.style.width = `${task.progress * 100}%`;
      row.querySelector(".task-state").textContent = task.speed || task.state;
      if (!task.outputBytes) row.querySelector(".task-size strong").textContent = `${percent}%`;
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
    if (state.view === "library") patchLibraryStatus();
    patchSidebar();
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

  const syncEnabled = () => document.querySelector("#sync-seek")?.checked ?? true;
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

  const playButton = document.querySelector('[data-action="sync-play"]');
  const seek = document.querySelector("#compare-seek");
  const clock = document.querySelector("[data-compare-time]");
  const lead = () => playableCompareVideo(videos);
  const showTime = () => {
    const video = lead();
    if (clock) clock.textContent = `${formatDuration(video.currentTime) === "—" ? "0:00" : formatDuration(video.currentTime)} / ${formatDuration(video.duration)}`;
    if (seek && Number.isFinite(video.duration) && video.duration > 0 && document.activeElement !== seek) {
      seek.value = String(Math.round((video.currentTime / video.duration) * 1000));
    }
  };
  const showPlaying = () => {
    if (playButton) playButton.innerHTML = lead().paused ? icons.play : icons.pause;
  };
  const showUnplayable = (video) => {
    if (!video.error || video.parentElement.querySelector(`[data-unplayable="${videos.indexOf(video)}"]`)) return;
    if (video === master) follower.muted = false;
    const note = document.createElement("span");
    note.className = `video-error ${video === master ? "left" : "right"}`;
    note.dataset.unplayable = String(videos.indexOf(video));
    note.textContent = `This browser can't play the ${video === master ? "original" : "compressed"} file. The clock and seek bar follow the other video.`;
    video.parentElement.append(note);
  };
  for (const video of videos) {
    listen(video, "timeupdate", showTime);
    listen(video, "loadedmetadata", showTime);
    listen(video, "play", showPlaying);
    listen(video, "pause", showPlaying);
    listen(video, "error", () => {
      showUnplayable(video);
      showTime();
      showPlaying();
    });
    showUnplayable(video);
  }
  if (seek) {
    listen(seek, "input", () => {
      const video = lead();
      if (Number.isFinite(video.duration)) video.currentTime = (Number(seek.value) / 1000) * video.duration;
    });
  }

  const setRate = (video, rate) => {
    if (video.playbackRate !== rate) video.playbackRate = rate;
  };
  const buffered = (video) => !video.seeking && video.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA;
  let nextHardSeek = 0;
  const maintainSync = () => {
    if (syncEnabled() && !master.paused && !follower.paused && !(buffered(master) && buffered(follower))) {
      videos.forEach((video) => setRate(video, 0));
    } else if (syncEnabled() && !master.paused && !follower.paused) {
      const drift = follower.currentTime - master.currentTime;
      if (Math.abs(drift) > HARD_SYNC_DRIFT_SECONDS * Math.max(1, selectedPlaybackRate)) {
        if (performance.now() >= nextHardSeek) {
          videos.forEach((video) => setRate(video, 0));
          setTime(follower, master.currentTime);
          nextHardSeek = performance.now() + HARD_SYNC_COOLDOWN_MS;
        }
        setRate(follower, selectedPlaybackRate);
      } else {
        const correction = Math.round(Math.max(-0.04, Math.min(0.04, drift * 0.5)) * 100) / 100;
        setRate(follower, selectedPlaybackRate * (1 - correction));
        setRate(master, selectedPlaybackRate);
      }
    } else {
      videos.forEach((video) => setRate(video, selectedPlaybackRate));
    }
    animationFrame = requestAnimationFrame(maintainSync);
  };
  animationFrame = requestAnimationFrame(maintainSync);

  comparisonSyncCleanup = () => {
    cancelAnimationFrame(animationFrame);
    listeners.forEach((remove) => remove());
  };
}

function playableCompareVideo(videos) {
  return videos.find((video) => !video.error) || videos[0];
}

function openComparison(task) {
  if (!task) return;
  if (comparisonSyncCleanup) {
    comparisonSyncCleanup();
    comparisonSyncCleanup = null;
  }
  document.querySelector(".compare-backdrop")?.remove();
  state.compare = task;
  document.querySelector(".shell")?.insertAdjacentHTML("beforeend", previewDialog(task));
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
    if (state.encodeOpen) readSettings();
    const view = viewButton.dataset.view;
    state.encodeOpen = view === "encode";
    state.view = view === "encode" ? "library" : view;
    if (state.compare && state.compare.id !== "preview") state.compare = null;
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
    state.rootInput = "";
    state.rootDialog = true;
    render();
    setTimeout(() => document.querySelector("[data-root-input]")?.focus(), 0);
  }
  if (action === "close-root-dialog" && event.target === actionButton) {
    state.rootDialog = false;
    render();
  }
  if (action === "set-root") await setRootFromInput();
  if (action === "remove-root") {
    const roots = libraryRoots();
    const removed = roots.find((root) => root.path === actionButton.dataset.path);
    const paths = roots.map((root) => root.path).filter((path) => path !== actionButton.dataset.path);
    await applyLibrary(paths, null, `Removed ${removed?.name || "folder"} · Library`);
  }
  if (action === "pick-root") await pickRoot(actionButton.dataset.add === "1");
  if (action === "open-folder") await openFolderDialog();
  if (action === "open-problems") openProblemsDialog();
  if (action === "close-problems" && event.target === actionButton) {
    state.problemsDialog = false;
    render();
  }
  if (action === "close-folder" && event.target === actionButton) {
    state.folderDialog = false;
    render();
  }
  if (action === "choose-current") {
    state.chosenFolder = state.folder.path;
    await scan();
  }
  if (action === "scan") await scan();
  if (action === "open-encode") {
    state.encodeOpen = true;
    render();
  }
  if (action === "close-encode" && (event.target === actionButton || actionButton.tagName === "BUTTON")) {
    readSettings();
    state.encodeOpen = false;
    render();
  }
  if (action === "set-verdict") {
    state.filters.verdict = actionButton.dataset.verdict;
    state.activeSavedFilter = "";
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    saveLibraryPreferences();
    render();
  }
  if (action === "set-folder-prefix") {
    state.folderPrefix = actionButton.dataset.prefix;
    state.libraryVisibleCount = LIBRARY_PAGE_SIZE;
    state.view = "library";
    render();
  }
  if (action === "apply-saved") {
    state.activeSavedFilter = actionButton.dataset.id;
    applySavedFilter();
  }
  if (action === "focus-video") focusVideo(actionButton.dataset.path);
  if (action === "toggle-select") {
    const path = actionButton.dataset.path;
    state.selected.has(path) ? state.selected.delete(path) : state.selected.add(path);
    updateSelectionUI();
  }
  if (action === "review-tab") {
    state.reviewTab = actionButton.dataset.tab;
    if (state.reviewTab === "history") state.compare = null;
    render();
  }
  if (action === "focus-review") {
    selectedPlaybackRate = 1;
    state.compare = findReview(actionButton.dataset.job, actionButton.dataset.task) || null;
    render();
  }
  if (action === "compare-mode") {
    state.compareMode = actionButton.dataset.mode;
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
    fillMediaInfo(video.path);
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
  if (action === "close-compare") {
    closeComparison();
  }
  if (action === "sync-play") {
    const videos = [...document.querySelectorAll("[data-compare-video]")];
    if (videos.some((video) => video.paused && !video.error)) {
      const time = playableCompareVideo(videos).currentTime;
      const playback = videos.filter((video) => !video.error).map((video) => {
        video.currentTime = time;
        return video.play();
      });
      Promise.allSettled(playback);
    } else {
      videos.forEach((video) => video.pause());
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
    const recent = state.recentFolders.find((folder) => String(folder.id) === event.target.value);
    if (recent) await applyLibrary(recent.paths || [recent.path], recent);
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
    ["crf", "preset", "maxHeight", "audio", "audioBitrate", "container", "postfix", "parallelism"].includes(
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
  if (event.target.id === "wipe") {
    event.target.closest(".wipe")?.style.setProperty("--wipe", `${event.target.value}%`);
  }
});

app.addEventListener("keydown", (event) => {
  if (event.target.matches("[data-root-input]") && event.key === "Enter") {
    event.preventDefault();
    setRootFromInput();
  }
});

const REVIEW_KEYS = { a: "delete-original", b: "keep-both", r: "reject-compressed", " ": "sync-play" };

document.addEventListener("keydown", (event) => {
  if (event.key === "Escape") {
    if (state.compare?.id === "preview") closeComparison();
    else if (state.folderDialog || state.rootDialog || state.problemsDialog) {
      state.folderDialog = false;
      state.rootDialog = false;
      state.problemsDialog = false;
      render();
    } else if (state.encodeOpen) {
      readSettings();
      state.encodeOpen = false;
      render();
    }
    return;
  }
  if (event.ctrlKey || event.metaKey || event.altKey || event.target.closest("input, select, textarea")) return;
  if (state.view !== "review" || state.reviewTab !== "waiting" || !state.compare) return;
  const key = event.key.toLowerCase();
  if (key === "j" || key === "k") {
    const tasks = pendingReviewTasks();
    const index = tasks.findIndex((task) => task.id === state.compare.id && task.jobId === state.compare.jobId);
    const next = tasks[index + (key === "j" ? 1 : -1)];
    if (next) {
      state.compare = next;
      render();
    }
  } else if (REVIEW_KEYS[key]) {
    event.preventDefault();
    document.querySelector(`[data-action="${REVIEW_KEYS[key]}"]:not(:disabled)`)?.click();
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
