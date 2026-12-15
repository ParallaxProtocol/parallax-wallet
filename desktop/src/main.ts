import { execFile, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
import {
  app,
  BrowserWindow,
  clipboard,
  dialog,
  ipcMain,
  IpcMainEvent,
  IpcMainInvokeEvent,
  Menu,
  nativeTheme,
  net,
  powerMonitor,
  powerSaveBlocker,
  protocol,
  Rectangle,
  screen,
  shell,
  session,
  systemPreferences,
  nativeImage,
  Tray,
} from "electron";
import { Backend } from "./backend";

/**
 * The Electron shell of Parallax Wallet. It starts the Go backend
 * (parallax-backend, see main.go and bridge.go), shows the React frontend
 * in a sandboxed window, and relays the frontend's calls and the backend's
 * events between the two (preload.ts exposes them as window.parallax).
 */

/** The Vite dev server, when running `npm run dev`; unset in packaged builds. */
const DEV_URL = process.env.PARALLAX_DEV_URL;
const APP_ORIGIN = "app://parallax";

/**
 * The development profile (make dev PROFILE=<name>): a separate copy of the
 * app, with its own Electron profile (and so its own single-instance lock)
 * and its own backend state in <config>/Parallax-<name> (backend Profile).
 * Packaged apps have none.
 */
const PROFILE = (() => {
  const p = process.env.PARALLAX_PROFILE ?? "";
  return !app.isPackaged && /^[a-z0-9][a-z0-9-]{0,31}$/.test(p) ? p : "";
})();
if (PROFILE) app.setPath("userData", path.join(app.getPath("appData"), `Parallax Wallet (${PROFILE})`));
// The end-to-end tests give each app a folder of its own (e2e/fixtures.ts):
// on macOS Electron finds its own by the system, not by $HOME. Packaged
// apps have none
const TEST_USER_DATA = process.env.PARALLAX_USER_DATA;
if (!app.isPackaged && TEST_USER_DATA) app.setPath("userData", TEST_USER_DATA);
const isMac = process.platform === "darwin";
const isWindows = process.platform === "win32";
const isLinux = process.platform === "linux";

// What the frontend may load and run. Inline styles stay allowed: Motion
// animates through the style attribute.
const CSP = [
  "default-src 'self'",
  "script-src 'self'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data:",
  "font-src 'self'",
  "connect-src 'self'",
  "object-src 'none'",
  "base-uri 'none'",
  "form-action 'none'",
  "frame-ancestors 'none'",
].join("; ");

const MIME: Record<string, string> = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".json": "application/json",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".woff": "font/woff",
  ".ico": "image/x-icon",
};

/** Where the built frontend and the backend binary live, packaged or not. */
function resources() {
  const key = `${isMac ? "mac" : isWindows ? "win" : "linux"}-${process.arch}`;
  const exe = isWindows ? "parallax-backend.exe" : "parallax-backend";
  if (app.isPackaged) {
    return {
      frontend: path.join(process.resourcesPath, "frontend"),
      backend: path.join(process.resourcesPath, "backend", exe),
    };
  }
  const root = path.resolve(__dirname, "..", "..");
  return {
    frontend: path.join(root, "frontend", "dist"),
    backend: process.env.PARALLAX_BACKEND_BIN || path.join(root, "build", "backend", key, exe),
  };
}

protocol.registerSchemesAsPrivileged([
  { scheme: "app", privileges: { standard: true, secure: true, supportFetchAPI: true } },
]);

const backend = new Backend();
// The end-to-end tests reach the backend through this when the window can't
// answer, to keep where it stood with a failure (e2e/fixtures.ts). Packaged
// apps have none
if (!app.isPackaged && TEST_USER_DATA) (globalThis as { parallaxBackend?: Backend }).parallaxBackend = backend;
let mainWindow: BrowserWindow | null = null;
let quitting = false;

/**
 * Background (tray) mode (PQ-ACCOUNT-SPEC.md §10.4, D18): with it on,
 * closing the window hides it and leaves the app in the tray, so the node
 * stays in sync and the backend keeps sending quantum-safe payments that
 * wait for a block (it signs nothing new while the wallet is locked);
 * Quit, from the tray or the app menu, still quits. The frontend sets it
 * from the Settings, with the tray's labels in the app's language. Where
 * the desktop shows no tray (GNOME without an extension), the window
 * isn't hidden, as nothing would bring it back: closing it quits, and
 * Settings says so.
 */
let keepRunning = false;
let tray: Tray | null = null;
let trayLabels = { open: "Open Parallax Wallet", quit: "Quit", tip: "Parallax Wallet" };
/** Whether the desktop shows the tray, as last looked (hasTray). */
let trayShown = !isLinux;

/**
 * hasTray reports whether the desktop shows tray icons: always on macOS
 * and Windows; on Linux when a StatusNotifier host is there (KDE, Cinnamon,
 * XFCE, GNOME with an AppIndicator extension), asked on the session bus.
 * What can't be asked counts as none.
 */
function hasTray(): Promise<boolean> {
  if (!isLinux) return Promise.resolve(true);
  const name = "org.kde.StatusNotifierWatcher";
  const ask = (cmd: string, args: string[], yes: RegExp) =>
    new Promise<boolean | null>((resolve) =>
      execFile(cmd, args, { timeout: 2000 }, (err, out) => resolve(err ? null : yes.test(out))),
    );
  return ask(
    "gdbus",
    [
      "call",
      "--session",
      "--dest",
      "org.freedesktop.DBus",
      "--object-path",
      "/org/freedesktop/DBus",
      "--method",
      "org.freedesktop.DBus.NameHasOwner",
      name,
    ],
    /\btrue\b/,
  )
    .then(
      (r) =>
        r ??
        ask(
          "dbus-send",
          [
            "--session",
            "--print-reply",
            "--dest=org.freedesktop.DBus",
            "/org/freedesktop/DBus",
            "org.freedesktop.DBus.NameHasOwner",
            `string:${name}`,
          ],
          /boolean true/,
        ),
    )
    .then((r) => r === true);
}

/**
 * trayIcon is the tray's icon, small: macOS's menu bar takes a template
 * image (the mark alone, which it tints), Windows an .ico of its sizes,
 * Linux the app's icon at 16 and 32 pixels.
 */
function trayIcon() {
  const dir = path.join(__dirname, "..", "resources");
  if (isMac) {
    const image = nativeImage.createFromPath(path.join(dir, "trayTemplate.png"));
    image.setTemplateImage(true);
    return image;
  }
  return path.join(dir, isWindows ? "tray.ico" : "tray.png");
}

function showWindow() {
  if (!mainWindow) return;
  mainWindow.show();
  if (mainWindow.isMinimized()) mainWindow.restore();
  mainWindow.focus();
}

function updateTray() {
  if (!keepRunning) {
    tray?.destroy();
    tray = null;
    return;
  }
  if (!tray) {
    tray = new Tray(trayIcon());
    tray.on("click", showWindow);
  }
  tray.setToolTip(trayLabels.tip);
  tray.setContextMenu(
    Menu.buildFromTemplate([
      { label: trayLabels.open, click: showWindow },
      { type: "separator" },
      { label: trayLabels.quit, click: () => app.quit() },
    ]),
  );
}
/** Runs once the backend has stopped, just before the process exits (restart after an update). */
let afterStop: (() => void) | null = null;
/** The code the app exits with once the backend has stopped. */
let exitCode = 0;
/**
 * What a development run exits with to be started again: desktop/scripts/dev.mjs
 * runs Electron itself, and on its exit stops the dev server too, so a
 * relaunch from here would come up with no page to load.
 */
const DEV_RESTART_CODE = 75;

/**
 * Starting the app at login. macOS and Windows keep login items
 * themselves; on Linux it is an XDG autostart entry. It needs a packaged
 * app: in development the executable is Electron itself.
 */
const AUTOSTART_FILE = path.join(app.getPath("appData"), "autostart", "parallax-wallet-app.desktop");

/** The file to launch: the AppImage or portable executable the app runs from, else the app itself. */
function launchTarget() {
  return process.env.APPIMAGE || process.env.PORTABLE_EXECUTABLE_FILE || process.execPath;
}

function openAtLogin(): boolean {
  if (!isMac && !isWindows) return fs.existsSync(AUTOSTART_FILE);
  return app.getLoginItemSettings(isWindows ? { path: launchTarget() } : undefined).openAtLogin;
}

function setOpenAtLogin(on: boolean) {
  if (isMac || isWindows) {
    app.setLoginItemSettings({ openAtLogin: on, ...(isWindows ? { path: launchTarget() } : {}) });
    return;
  }
  if (!on) {
    fs.rmSync(AUTOSTART_FILE, { force: true });
    return;
  }
  const exec = `"${launchTarget().replace(/(["\\`$])/g, "\\$1")}"`;
  fs.mkdirSync(path.dirname(AUTOSTART_FILE), { recursive: true });
  fs.writeFileSync(
    AUTOSTART_FILE,
    [
      "[Desktop Entry]",
      "Type=Application",
      "Name=Parallax Wallet",
      `Exec=${exec}`,
      "X-GNOME-Autostart-enabled=true",
      "",
    ].join("\n"),
  );
}

/** Holds the system awake while the frontend asks (syncing, if the user wants it). */
let sleepBlocker: number | null = null;

function keepAwake(on: boolean) {
  if (on && sleepBlocker === null) {
    sleepBlocker = powerSaveBlocker.start("prevent-app-suspension");
  } else if (!on && sleepBlocker !== null) {
    powerSaveBlocker.stop(sleepBlocker);
    sleepBlocker = null;
  }
}

/**
 * The backend's own command-line flags, from the saved config. Metrics
 * collection is decided once, from argv, as the daemon starts
 * (support/metrics). The cheap counters are always on, as the app shows
 * some of them (the network traffic); the Metrics setting adds the costly
 * ones, and the endpoint serving them (app.go).
 * The path is Go's os.UserConfigDir()/Parallax/gui.json (backend/config.go).
 */
function backendArgs(): string[] {
  try {
    const file = path.join(app.getPath("appData"), PROFILE ? `Parallax-${PROFILE}` : "Parallax", "gui.json");
    const cfg = JSON.parse(fs.readFileSync(file, "utf8")) as { metrics?: boolean; metricsExpensive?: boolean };
    const args = ["--metrics"];
    if (cfg.metrics && cfg.metricsExpensive) args.push("--metrics.expensive");
    return args;
  } catch {
    return ["--metrics"]; // no config yet: a fresh install
  }
}

/**
 * secretHash is what clearClipboardIf compares (preload.ts makes the same):
 * SHA-256 of the text trimmed, its spaces single, lower-cased and without
 * a leading 0x, so a phrase or key pasted with a newline after, or a key
 * with its 0x, is the one imported.
 */
function secretHash(text: string): string {
  const normal = text.trim().replace(/\s+/g, " ").toLowerCase().replace(/^0x/, "");
  return createHash("sha256").update(normal).digest("hex");
}

/** Only the app's own pages may use the bridge. */
function trusted(event: IpcMainInvokeEvent | IpcMainEvent): boolean {
  const url = event.senderFrame?.url ?? "";
  return url.startsWith(`${APP_ORIGIN}/`) || (!!DEV_URL && url.startsWith(DEV_URL));
}

function openExternal(url: string) {
  try {
    const u = new URL(url);
    if (u.protocol === "http:" || u.protocol === "https:") shell.openExternal(u.toString());
  } catch {
    /* not a URL: ignore */
  }
}

/**
 * Saves a wallet backup, an account's keystore file, where the user picks.
 * Only an encrypted keystore file is written: the renderer can't use this
 * to put arbitrary content on disk, nor choose the path itself. The file is
 * readable by its owner only.
 */
async function saveBackup(fileName: string, contents: string): Promise<boolean> {
  if (contents.length > 64 * 1024 || !isKeystoreFile(contents)) return false;
  // The keystore's own name (UTC--<time>--<address>), stripped of anything a path could use
  const name = path.basename(fileName).replace(/[^\w.-]/g, "_") || "parallax-keystore.json";
  const opts = {
    title: "Save wallet backup",
    defaultPath: path.join(documentsDir(), name.endsWith(".json") ? name : `${name}.json`),
    filters: [{ name: "Keystore file", extensions: ["json"] }],
  };
  const res = mainWindow ? await dialog.showSaveDialog(mainWindow, opts) : await dialog.showSaveDialog(opts);
  if (res.canceled || !res.filePath) return false;
  await fs.promises.writeFile(res.filePath, contents, { mode: 0o600 });
  // writeFile's mode applies only to a new file: tighten one it replaced too
  await fs.promises.chmod(res.filePath, 0o600).catch(() => {});
  return true;
}

/**
 * Asks for a folder to move a store to (backend/storage.go), or for the
 * node's data folder: opened at start, the folder there now (or the
 * nearest one above it that exists yet), else Documents. The folder may
 * be made in the dialog; the backend checks what it's given. Null if
 * cancelled.
 */
async function pickFolder(title: string, start: string): Promise<string | null> {
  let at = path.isAbsolute(start) ? path.normalize(start) : "";
  while (at && !fs.existsSync(at)) {
    const up = path.dirname(at);
    at = up === at ? "" : up;
  }
  const opts: Electron.OpenDialogOptions = {
    title: title.slice(0, 120),
    defaultPath: at || documentsDir(),
    properties: ["openDirectory", "createDirectory", "promptToCreate"],
  };
  const res = mainWindow ? await dialog.showOpenDialog(mainWindow, opts) : await dialog.showOpenDialog(opts);
  if (res.canceled || res.filePaths.length === 0) return null;
  return res.filePaths[0];
}

/**
 * Where the save and open dialogs start: the user's Documents folder, or
 * their home where the system can't say where Documents is (on Windows, a
 * folder redirected away or gone), rather than fail the save before it
 * even asks.
 */
function documentsDir(): string {
  try {
    return app.getPath("documents");
  } catch {
    return app.getPath("home");
  }
}

/**
 * Saves exported contacts (backend/contacts.go) where the user
 * picks, as JSON or CSV. Nothing in it is secret, but it says who the user
 * pays, so it is written private to them like a backup.
 */
async function saveContacts(format: "json" | "csv", contents: string): Promise<boolean> {
  if (contents.length > 8 * 1024 * 1024) return false;
  const date = new Date().toISOString().slice(0, 10);
  const opts = {
    title: "Export contacts",
    defaultPath: path.join(documentsDir(), `parallax-contacts-${date}.${format}`),
    filters: [format === "json" ? { name: "JSON", extensions: ["json"] } : { name: "CSV", extensions: ["csv"] }],
  };
  const res = mainWindow ? await dialog.showSaveDialog(mainWindow, opts) : await dialog.showSaveDialog(opts);
  if (res.canceled || !res.filePath) return false;
  await fs.promises.writeFile(res.filePath, contents, { mode: 0o600 });
  await fs.promises.chmod(res.filePath, 0o600).catch(() => {});
  return true;
}

/**
 * Asks where to save an account's exported activity (backend/history_read.go
 * writes it there, as it can be large): a .csv path, or null if cancelled.
 */
async function pickHistoryPath(fileName: string): Promise<string | null> {
  const name = path.basename(fileName).replace(/[^\w.-]/g, "_") || "parallax-activity.csv";
  const opts = {
    title: "Export activity",
    defaultPath: path.join(documentsDir(), name.toLowerCase().endsWith(".csv") ? name : `${name}.csv`),
    filters: [{ name: "CSV", extensions: ["csv"] }],
  };
  const res = mainWindow ? await dialog.showSaveDialog(mainWindow, opts) : await dialog.showSaveDialog(opts);
  if (res.canceled || !res.filePath) return null;
  return res.filePath.toLowerCase().endsWith(".csv") ? res.filePath : `${res.filePath}.csv`;
}

/**
 * Saves an offline signing document (backend/offline.go): a signing
 * request or a signed transaction, to carry between the online wallet and
 * the offline signer on a drive. Only those two kinds are written.
 */
async function saveSigningDoc(fileName: string, contents: string): Promise<boolean> {
  if (contents.length > 8 * 1024) return false;
  try {
    const t = (JSON.parse(contents) as { type?: unknown }).type;
    const kinds = [
      "parallax-sign-request",
      "parallax-signed-tx",
      "parallax-sign-message-request",
      "parallax-signed-message",
    ];
    if (typeof t !== "string" || !kinds.includes(t)) return false;
  } catch {
    return false;
  }
  const name = path.basename(fileName).replace(/[^\w.-]/g, "_") || "parallax-signing.json";
  const opts = {
    title: "Save for offline signing",
    defaultPath: path.join(documentsDir(), name.endsWith(".json") ? name : `${name}.json`),
    filters: [{ name: "JSON", extensions: ["json"] }],
  };
  const res = mainWindow ? await dialog.showSaveDialog(mainWindow, opts) : await dialog.showSaveDialog(opts);
  if (res.canceled || !res.filePath) return false;
  await fs.promises.writeFile(res.filePath, contents, { mode: 0o600 });
  await fs.promises.chmod(res.filePath, 0o600).catch(() => {});
  return true;
}

/**
 * The permissions the app's own pages get: the clipboard (the copy buttons
 * write it; pasting a signing document reads it) and the camera, for
 * scanning signing QR codes, video only. Every other permission, and any
 * other page, is refused.
 */
const CLIPBOARD = new Set(["clipboard-sanitized-write", "clipboard-read"]);

function guardPermissions() {
  const own = (url: string) => url.startsWith(`${APP_ORIGIN}/`) || (!!DEV_URL && url.startsWith(DEV_URL));
  session.defaultSession.setPermissionRequestHandler((wc, permission, callback, details) => {
    const media = details as { mediaTypes?: string[]; requestingUrl?: string };
    if (!own(media.requestingUrl ?? wc.getURL())) return callback(false);
    if (CLIPBOARD.has(permission)) return callback(true);
    const videoOnly = !!media.mediaTypes?.length && media.mediaTypes.every((m) => m === "video");
    callback(permission === "media" && videoOnly);
  });
  session.defaultSession.setPermissionCheckHandler((_wc, permission, origin, details) => {
    if (!own(`${origin}/`)) return false;
    if (CLIPBOARD.has(permission)) return true;
    return permission === "media" && (details as { mediaType?: string }).mediaType !== "audio";
  });
}

/** Whether s is a Web3 Secret Storage keystore file: an encrypted key, never a plain one. */
function isKeystoreFile(s: string): boolean {
  try {
    const v = JSON.parse(s) as { crypto?: { ciphertext?: unknown; kdf?: unknown }; Crypto?: unknown };
    const c = (v.crypto ?? v.Crypto) as { ciphertext?: unknown; kdf?: unknown } | undefined;
    return typeof c?.ciphertext === "string" && (c.kdf === "scrypt" || c.kdf === "pbkdf2");
  } catch {
    return false;
  }
}

function serveFrontend(dir: string) {
  protocol.handle("app", async (req) => {
    const { pathname } = new URL(req.url);
    const rel = decodeURIComponent(pathname === "/" ? "/index.html" : pathname);
    const file = path.join(dir, path.normalize(rel));
    if (!file.startsWith(dir + path.sep) || !fs.existsSync(file)) {
      return new Response("not found", { status: 404 });
    }
    const res = await net.fetch(pathToFileURL(file).toString());
    const headers = new Headers({
      "Content-Type": MIME[path.extname(file).toLowerCase()] ?? "application/octet-stream",
      "Content-Security-Policy": CSP,
    });
    return new Response(res.body, { status: res.status, headers });
  });
}

/**
 * The window has no title bar of its own: the sidebar and the toolbar run
 * up to the top edge and the toolbar is the drag area, as in native apps.
 * macOS keeps its traffic lights, in a row of their own over the toolbar
 * (the frontend's TRAFFIC_LIGHTS_ROW, 32px), centred in it;
 * Windows and Linux draw their controls over the toolbar's right end, in
 * the window's colours (the frontend's --background: black, or a soft
 * white in the light theme), which follow the theme.
 */
const TOOLBAR_HEIGHT = 52;

function chrome() {
  const dark = nativeTheme.shouldUseDarkColors;
  const bg = dark ? "#000000" : "#f6f6f7";
  return {
    background: bg,
    // The controls' face is see-through, over whatever the page shows there
    overlay: { color: "#00000000", symbolColor: dark ? "#ececee" : "#1d1d1f", height: TOOLBAR_HEIGHT },
  };
}

/** recolorWindow brings the window's own colours (its background, the title bar controls) in line with chrome(). */
function recolorWindow(win: BrowserWindow) {
  if (isMac || win.isDestroyed()) return;
  const next = chrome();
  win.setBackgroundColor(next.background);
  win.setTitleBarOverlay(next.overlay);
}

/** Where the window's size and place are kept between launches. */
const WINDOW_STATE_FILE = path.join(app.getPath("userData"), "window.json");

type WindowState = Rectangle & { maximized?: boolean };

/**
 * The window's size and place: as it was left, if that still shows on one of
 * the screens, else 1440×900 (no more than the screen has room for) centred.
 */
function windowState(): Partial<WindowState> {
  try {
    const s = JSON.parse(fs.readFileSync(WINDOW_STATE_FILE, "utf8")) as WindowState;
    const onScreen = screen.getAllDisplays().some(({ workArea: a }) => {
      const w = Math.min(s.x + s.width, a.x + a.width) - Math.max(s.x, a.x);
      const h = Math.min(s.y + s.height, a.y + a.height) - Math.max(s.y, a.y);
      return w >= 100 && h >= 100;
    });
    if (onScreen && s.width > 0 && s.height > 0) return s;
  } catch {
    // none saved yet, or unreadable: the default
  }
  const area = screen.getPrimaryDisplay().workAreaSize;
  return { width: Math.min(1440, area.width - 40), height: Math.min(900, area.height - 40) };
}

function saveWindowState(win: BrowserWindow) {
  try {
    const state: WindowState = { ...win.getNormalBounds(), maximized: win.isMaximized() };
    fs.writeFileSync(WINDOW_STATE_FILE, JSON.stringify(state));
  } catch {
    // not kept: the next launch opens at the default
  }
}

/**
 * On Windows, the backend gives the shell's own processes the access list
 * it gives itself (backend/harden_windows.go HardenShell): other programs
 * of the user may wait on them, ask about them and end them, not read or
 * write their memory. This process holds the bridge's token, the window's
 * what's typed in it. Elsewhere one process can't do this for another.
 */
function shieldShell(win: BrowserWindow) {
  if (!isWindows || win.isDestroyed()) return;
  const pids = [process.pid, win.webContents.getOSProcessId()];
  backend
    .call("HardenShell", [pids])
    .then((res) => {
      if (res.error) console.error(`shielding the shell: ${res.error}`);
      else if (!app.isPackaged) console.error(`shielded the shell's processes ${pids.join(", ")}`);
    })
    .catch((e) => console.error(`shielding the shell: ${e instanceof Error ? e.message : e}`));
}

function createWindow() {
  const look = chrome();
  const { maximized, ...bounds } = windowState();
  const win = new BrowserWindow({
    ...bounds,
    minWidth: 900,
    minHeight: 600,
    show: false,
    title: PROFILE ? `Parallax Wallet (${PROFILE})` : "Parallax Wallet",
    backgroundColor: look.background,
    titleBarStyle: isMac ? "hiddenInset" : "hidden",
    ...(isMac ? { trafficLightPosition: { x: 16, y: 9 } } : { titleBarOverlay: look.overlay }),
    icon: isWindows || isMac ? undefined : path.join(__dirname, "..", "resources", "icon.png"),
    autoHideMenuBar: true,
    webPreferences: {
      preload: path.join(__dirname, "preload.js"),
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
      spellcheck: false,
    },
  });
  // A profile's name stays in the title, for telling the copies apart
  if (PROFILE) win.on("page-title-updated", (e) => e.preventDefault());
  mainWindow = win;
  // Each time the page loads (a reload may bring a new renderer process)
  win.webContents.on("did-finish-load", () => shieldShell(win));
  win.once("ready-to-show", () => {
    if (maximized) win.maximize();
    win.show();
  });
  win.on("close", (e) => {
    saveWindowState(win);
    // In background mode the window only hides: the app runs on, in the tray.
    // With no tray to bring it back, it closes as without
    if (keepRunning && trayShown && !quitting) {
      e.preventDefault();
      win.hide();
    }
  });
  const recolor = () => recolorWindow(win);
  nativeTheme.on("updated", recolor);
  win.on("closed", () => {
    nativeTheme.off("updated", recolor);
    mainWindow = null;
  });

  // Links leave the app for the default browser; the window itself never navigates away
  win.webContents.setWindowOpenHandler(({ url }) => {
    openExternal(url);
    return { action: "deny" };
  });
  win.webContents.on("will-navigate", (e, url) => {
    const own = url.startsWith(`${APP_ORIGIN}/`) || (!!DEV_URL && url.startsWith(DEV_URL));
    if (!own) {
      e.preventDefault();
      openExternal(url);
    }
  });
  if (DEV_URL) {
    win.webContents.on("before-input-event", (_e, input) => {
      if (input.type === "keyDown" && input.key === "F12") win.webContents.toggleDevTools();
    });
  }

  win.loadURL(DEV_URL ?? `${APP_ORIGIN}/index.html`);
}

/**
 * Restarts onto an installed update, once the backend has stopped: runs the
 * Windows installer (which starts the app when done), or relaunches the
 * AppImage, the portable executable or the app itself.
 */
function restart(installer: string) {
  const relaunchArgs = ["--relaunch"];
  afterStop = () => {
    const detached = { detached: true, stdio: "ignore" as const };
    if (DEV_URL) {
      // The dev script starts Electron again, with its dev server still up
      exitCode = DEV_RESTART_CODE;
    } else if (installer && isWindows) {
      spawn(installer, ["/S", "--updated", "--force-run"], detached).unref();
    } else if (process.env.APPIMAGE) {
      spawn(process.env.APPIMAGE, relaunchArgs, detached).unref();
    } else if (process.env.PORTABLE_EXECUTABLE_FILE) {
      spawn(process.env.PORTABLE_EXECUTABLE_FILE, relaunchArgs, detached).unref();
    } else {
      app.relaunch({ args: [...process.argv.slice(1), ...relaunchArgs] });
    }
  };
  app.quit();
}

/**
 * Locks the wallet (backend/session.go) when the user steps away: the
 * system going to sleep, or its screen locking (macOS and Windows; Linux
 * desktops don't tell Electron).
 */
function lockOnAway() {
  const lock = () => void backend.call("WalletLock", []).catch(() => {});
  powerMonitor.on("suspend", lock);
  powerMonitor.on("lock-screen", lock);
}

function wireIpc() {
  guardPermissions();
  ipcMain.handle("backend:call", async (event, method: unknown, args: unknown) => {
    if (!trusted(event) || typeof method !== "string" || !Array.isArray(args)) {
      return { error: "rejected" };
    }
    try {
      return await backend.call(method, args);
    } catch (e) {
      return { error: e instanceof Error ? e.message : String(e) };
    }
  });
  ipcMain.handle("shell:openExternal", (event, url: unknown) => {
    if (trusted(event) && typeof url === "string") openExternal(url);
  });
  // A secret just imported from what was pasted leaves the clipboard: it's
  // cleared if it still holds it, told by the secret's hash only
  // (preload.ts clearClipboardIf), so the secret itself never reaches here
  ipcMain.handle("clipboard:clearIf", async (event, hashes: unknown) => {
    if (!trusted(event) || !Array.isArray(hashes) || !hashes.every((h) => typeof h === "string")) return false;
    const held = await clipboard.readText();
    if (!held || !hashes.includes(secretHash(held))) return false;
    await clipboard.clear();
    return true;
  });
  // Windows Security's Core isolation page, for Settings' Security's
  // Memory integrity row: this one address only, not one the page names
  ipcMain.on("security:openCoreIsolation", (event) => {
    if (trusted(event) && isWindows) shell.openExternal("windowsdefender://coreisolation");
  });
  // Whether this is the packaged app, for Settings' Security: its fuses and
  // sealed app.asar are the packaged binary's (electron-builder.yml)
  ipcMain.handle("security:packaged", (event) => trusted(event) && app.isPackaged);
  ipcMain.handle("login:get", (event) => {
    if (!trusted(event)) return { supported: false, enabled: false };
    return { supported: app.isPackaged, enabled: app.isPackaged && openAtLogin() };
  });
  ipcMain.handle("login:set", (event, on: unknown) => {
    if (trusted(event) && app.isPackaged && typeof on === "boolean") setOpenAtLogin(on);
  });
  ipcMain.handle("wallet:saveBackup", async (event, fileName: unknown, contents: unknown) => {
    if (!trusted(event) || typeof fileName !== "string" || typeof contents !== "string") return false;
    return saveBackup(fileName, contents);
  });
  ipcMain.handle("offline:save", async (event, fileName: unknown, contents: unknown) => {
    if (!trusted(event) || typeof fileName !== "string" || typeof contents !== "string") return false;
    return saveSigningDoc(fileName, contents);
  });
  ipcMain.handle("storage:pickFolder", async (event, title: unknown, start: unknown) => {
    if (!trusted(event) || typeof title !== "string") return null;
    return pickFolder(title, typeof start === "string" ? start : "");
  });
  // macOS asks the user once for the camera; elsewhere access is the OS's
  ipcMain.handle("camera:access", async (event) => {
    if (!trusted(event)) return false;
    if (!isMac) return true;
    if (systemPreferences.getMediaAccessStatus("camera") === "granted") return true;
    return systemPreferences.askForMediaAccess("camera");
  });
  ipcMain.handle("history:savePath", async (event, fileName: unknown) => {
    if (!trusted(event) || typeof fileName !== "string") return null;
    return pickHistoryPath(fileName);
  });
  ipcMain.handle("contacts:export", async (event, format: unknown, contents: unknown) => {
    if (!trusted(event) || (format !== "json" && format !== "csv") || typeof contents !== "string") return false;
    return saveContacts(format, contents);
  });
  ipcMain.on("power:keepAwake", (event, on: unknown) => {
    if (trusted(event) && typeof on === "boolean") keepAwake(on);
  });
  // Kept out of screenshots, recordings and screen shares while a secret shows (macOS and Windows)
  ipcMain.on("window:protect", (event, on: unknown) => {
    if (trusted(event) && typeof on === "boolean")
      BrowserWindow.fromWebContents(event.sender)?.setContentProtection(on);
  });
  ipcMain.on("tray:set", (event, cfg: unknown) => {
    if (!trusted(event) || typeof cfg !== "object" || cfg === null) return;
    const c = cfg as { keep?: unknown; open?: unknown; quit?: unknown; tip?: unknown };
    if (typeof c.keep !== "boolean") return;
    const text = (v: unknown, d: string) => (typeof v === "string" && v.length > 0 && v.length <= 80 ? v : d);
    keepRunning = c.keep;
    trayLabels = {
      open: text(c.open, trayLabels.open),
      quit: text(c.quit, trayLabels.quit),
      tip: text(c.tip, trayLabels.tip),
    };
    updateTray();
    // On, whether closing may hide the window: only with a tray to bring it back
    if (keepRunning) hasTray().then((shown) => (trayShown = shown));
  });
  // Whether the desktop shows the tray, looked at again each time it's asked (an extension may have come on)
  ipcMain.handle("tray:available", async (event) => {
    if (!trusted(event)) return false;
    trayShown = await hasTray();
    return trayShown;
  });
  ipcMain.on("theme:set", (event, pref: unknown) => {
    if (trusted(event) && (pref === "system" || pref === "light" || pref === "dark")) {
      nativeTheme.themeSource = pref;
    }
  });

  backend.on("event", (name: string, data: unknown) => {
    if (name === "app:restart") {
      restart((data as { installer?: string })?.installer ?? "");
      return;
    }
    mainWindow?.webContents.send("backend:event", name, data);
  });
  backend.on("exit", (code: number | null) => {
    if (quitting) return;
    dialog.showErrorBox(
      "Parallax Wallet stopped",
      `The Parallax backend exited unexpectedly (code ${code}).\n\n${backend.lastOutput()}`,
    );
    app.exit(1);
  });
}

async function boot() {
  const paths = resources();
  if (!DEV_URL) serveFrontend(paths.frontend);

  Menu.setApplicationMenu(
    isMac ? Menu.buildFromTemplate([{ role: "appMenu" }, { role: "editMenu" }, { role: "windowMenu" }]) : null,
  );

  wireIpc();
  lockOnAway();
  backend.start(
    paths.backend,
    backendArgs(),
    {
      ...process.env,
      // Lets the updater replace the portable executable rather than run an installer
      PARALLAX_PORTABLE_EXE: process.env.PORTABLE_EXECUTABLE_FILE ?? "",
    },
    !app.isPackaged,
  );

  try {
    await backend.ready;
    // Native surfaces (title bar, scrollbars, menus) follow the saved theme
    const cfg = await backend.call("GetConfig", []);
    const theme = (cfg.result as { theme?: string } | undefined)?.theme;
    if (theme === "light" || theme === "dark" || theme === "system") nativeTheme.themeSource = theme;
  } catch (e) {
    dialog.showErrorBox(
      "Parallax Wallet could not start",
      `${e instanceof Error ? e.message : String(e)}\n\n${backend.lastOutput()}`,
    );
    app.exit(1);
    return;
  }
  createWindow();
}

/**
 * One instance at a time: two would fight over the same chain database. A
 * restart after an update may start before the old instance has released
 * the lock, so a relaunched instance waits for it a few seconds.
 */
async function singleInstance(): Promise<boolean> {
  if (app.requestSingleInstanceLock()) return true;
  if (!process.argv.includes("--relaunch")) return false;
  for (let i = 0; i < 40; i++) {
    await new Promise((r) => setTimeout(r, 250));
    if (app.requestSingleInstanceLock()) return true;
  }
  return false;
}

// Windows shows notifications only for an app with an AppUserModelID: the appId in electron-builder.yml
if (isWindows) app.setAppUserModelId("org.parallaxprotocol.wallet");

singleInstance().then((ok) => {
  if (!ok) {
    app.quit();
    return;
  }
  app.on("second-instance", showWindow);
  // macOS: the Dock icon brings a hidden window back
  app.on("activate", showWindow);
  app.on("window-all-closed", () => app.quit());

  // Quitting waits for the backend to stop the node cleanly
  app.on("before-quit", (e) => {
    if (backend.exited && !afterStop) return;
    e.preventDefault();
    if (quitting) return;
    quitting = true;
    for (const w of BrowserWindow.getAllWindows()) w.hide();
    backend.stop().finally(() => {
      afterStop?.();
      app.exit(exitCode);
    });
  });

  app.whenReady().then(boot);
});
