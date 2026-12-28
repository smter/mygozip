import { defineConfig } from "mygo-cli";

// MyGoZip is a native-UI MyGo application: the window is drawn by package ui
// (see main.go), with no web frontend embedded or served.
export default defineConfig({
  name: "MyGoZip",
  identifier: "com.mygozip.app",
  version: "0.1.0",
  // The app's own icon (drawn for this project; not copied from NanaZip).
  icon: "assets/icons/app-icon.png",
  out: "build",
  // Native UI only: Linux packages need GTK alone and not WebKitGTK.
  linux: { webview: false },
});
