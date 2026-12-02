// Electron test window for the agent-desktop validation (#217).
// Test-only fixture: the renderer writes its observable state to
// $XMESH_AD_STATE, so the validator can read back what the engine did.
const { app, BrowserWindow } = require("electron");
const path = require("path");

const title = process.env.XMESH_AD_TITLE || "xmesh-ad-electron";

app.whenReady().then(() => {
  const win = new BrowserWindow({
    width: 640,
    height: 480,
    title,
    webPreferences: { nodeIntegration: true, contextIsolation: false },
  });
  win.loadFile(path.join(__dirname, "index.html"));
});

app.on("window-all-closed", () => app.quit());
