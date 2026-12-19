import { useEffect, useRef } from "react";
import { Events } from "@wailsio/runtime";

/** Subscribes to a backend event for the lifetime of the component. */
export function useEvent<T>(name: string, handler: (data: T) => void) {
  const ref = useRef(handler);
  ref.current = handler;
  useEffect(() => Events.On(name, (ev) => ref.current(ev.data as T)), [name]);
}

/** Logs a failed backend call; calls never throw into the UI. */
export function report(p: Promise<unknown>) {
  p.catch((err) => console.error(err));
}

// The links the app opens. AppService.OpenURL (ui/services.go) opens only
// these.
export const urls = {
  docs: "https://github.com/drivetek-sa/drivetek-connect-desktop/blob/drivetek/DRIVETEK.md",
  // This app's source and its license (AGPL-3.0): the legal notices the license asks the UI to show.
  source: "https://github.com/drivetek-sa/drivetek-connect-desktop",
  license: "https://github.com/drivetek-sa/drivetek-connect-desktop/blob/drivetek/LICENSE"
};

/** True in the Linux build (WebKitGTK), false on Windows (WebView2). */
export const isLinux = /Linux/.test(navigator.userAgent) && !/Windows/.test(navigator.userAgent);
