import React from "react";
import ReactDOM from "react-dom/client";
import App from "./App";
import "./index.css";

const memStore = new Map<string, string>();
let reqSeq = 1;
const inflight = new Map<number, { resolve: (v: any) => void; reject: (e: any) => void }>();

const PALETTES: Record<string, string[]> = {
  default: ["#3B82F6", "#F97316", "#10B981", "#EAB308"],
  spruce:  ["#1E6F5C", "#52796F", "#84A98C", "#D4A373"],
  ocean:   ["#2563EB", "#0EA5E9", "#06B6D4", "#6366F1"],
  warm:    ["#B45309", "#D97706", "#059669", "#64748B"],
  mono:    ["#18181B", "#52525B", "#71717A", "#A1A1AA"],
};

function applyLiveStyle(st: any) {
  if (!st || typeof st !== "object") return;
  const root = document.documentElement;
  if (typeof st.corners === "number" && !isNaN(st.corners)) {
    root.style.setProperty("--radius", `${Math.max(0, Math.min(20, st.corners))}px`);
  }
  if (typeof st.text_size === "number" && st.text_size >= 11 && st.text_size <= 20) {
    root.style.fontSize = `${st.text_size}px`;
  }
  if (st.font) {
    const fam: Record<string, string> = {
      sans: '"Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',
      serif: '"Newsreader", Georgia, Cambria, serif',
      editorial: '"Inter", -apple-system, sans-serif',
      mono: '"JetBrains Mono", ui-monospace, monospace',
    };
    root.style.fontFamily = fam[st.font] || fam.sans;
    document.body.style.fontFamily = fam[st.font] || fam.sans;
  }
  if (st.page_color) {
    const dark = root.classList.contains("dark");
    const pages: Record<string, [string, string]> = {
      default: dark ? ["40 7% 10%", "40 7% 13%"] : ["45 26% 97%", "0 0% 100%"],
      white:   ["0 0% 100%", "0 0% 99%"],
      paper:   ["42 30% 96%", "42 25% 99%"],
      slate:   ["210 20% 97%", "0 0% 100%"],
      dark:    ["240 6% 8%", "240 5% 12%"],
    };
    const p = pages[st.page_color];
    if (p) {
      root.classList.toggle("dark", st.page_color === "dark" || (st.page_color === "default" && dark));
      root.style.setProperty("--background", p[0]);
      root.style.setProperty("--card", p[1]);
    }
  }
  if (st.chart_palette && PALETTES[st.chart_palette]) {
    const cols = PALETTES[st.chart_palette];
    cols.forEach((hex, idx) => root.style.setProperty(`--chart-${idx + 1}`, hex));
  }
}

if (window.parent && window.parent !== window) {
  window.parent.postMessage({ type: "chartes:ready" }, "*");
}

window.addEventListener("message", (ev) => {
  const d = ev.data;
  if (!d || typeof d !== "object") return;
  if (d.type === "chartes:theme") {
    document.documentElement.classList.toggle("dark", d.theme === "dark");
    return;
  }
  if (d.type === "chartes:style") {
    applyLiveStyle(d.style);
    return;
  }
  if ((d.type === "chartes:storage:res" || d.type === "chartes:ai:res" || d.type === "chartes:backend:res") && inflight.has(d.reqId)) {
    const p = inflight.get(d.reqId)!;
    inflight.delete(d.reqId);
    if (d.ok) p.resolve(d.value);
    else p.reject(new Error(d.error || "host bridge error"));
  }
});

function callHost(msgType: string, payload: Record<string, any>, timeoutMs = 4500): Promise<any> {
  if (!window.parent || window.parent === window) {
    return Promise.reject(new Error("no host"));
  }
  const reqId = reqSeq++;
  return new Promise((resolve, reject) => {
    inflight.set(reqId, { resolve, reject });
    window.parent.postMessage({ type: msgType, reqId, ...payload }, "*");
    setTimeout(() => {
      if (inflight.has(reqId)) {
        inflight.delete(reqId);
        reject(new Error("timeout"));
      }
    }, timeoutMs);
  });
}

function parseShared(sharedOrOpts?: boolean | { shared?: boolean }): boolean {
  if (typeof sharedOrOpts === "boolean") return sharedOrOpts;
  if (sharedOrOpts && typeof sharedOrOpts === "object" && typeof sharedOrOpts.shared === "boolean") {
    return sharedOrOpts.shared;
  }
  return false;
}

function localKey(key: string, shared: boolean): string {
  return `chartes_app_local:${shared ? "shared" : "personal"}:${key}`;
}

function lsGet(key: string, shared: boolean): string | null {
  try { return window.localStorage.getItem(localKey(key, shared)); } catch { return memStore.get(localKey(key, shared)) ?? null; }
}
function lsSet(key: string, val: string, shared: boolean) {
  const lk = localKey(key, shared);
  memStore.set(lk, val);
  try { window.localStorage.setItem(lk, val); } catch {}
}
function lsDel(key: string, shared: boolean) {
  const lk = localKey(key, shared);
  memStore.delete(lk);
  try { window.localStorage.removeItem(lk); } catch {}
}
function lsList(prefix: string, shared: boolean): string[] {
  const base = localKey("", shared);
  const full = base + prefix;
  try {
    const out: string[] = [];
    for (let i = 0; i < window.localStorage.length; i++) {
      const k = window.localStorage.key(i);
      if (k && k.startsWith(full)) out.push(k.slice(base.length));
    }
    return out;
  } catch {
    return Array.from(memStore.keys()).filter((k) => k.startsWith(full)).map((k) => k.slice(base.length));
  }
}

// Persistent KV storage with Personal (default) vs Shared ({ shared: true } or boolean true) scopes
(window as any).storage = {
  async get(key: string, sharedOrOpts?: boolean | { shared?: boolean }) {
    const shared = parseShared(sharedOrOpts);
    try {
      const r = await callHost("chartes:storage", { op: "get", key, shared }, 4000);
      if (r && r.exists) return { key, value: r.value, shared };
      return null;
    } catch {
      const v = lsGet(key, shared);
      return v !== null ? { key, value: v, shared } : null;
    }
  },
  async set(key: string, value: string, sharedOrOpts?: boolean | { shared?: boolean }) {
    const shared = parseShared(sharedOrOpts);
    const s = String(value);
    lsSet(key, s, shared);
    try { await callHost("chartes:storage", { op: "set", key, value: s, shared }, 4000); } catch {}
    return { key, value: s, shared };
  },
  async delete(key: string, sharedOrOpts?: boolean | { shared?: boolean }) {
    const shared = parseShared(sharedOrOpts);
    lsDel(key, shared);
    try { await callHost("chartes:storage", { op: "delete", key, shared }, 4000); } catch {}
    return { key, deleted: true, shared };
  },
  async list(prefix = "", sharedOrOpts?: boolean | { shared?: boolean }) {
    const shared = parseShared(sharedOrOpts);
    try {
      const r = await callHost("chartes:storage", { op: "list", prefix, shared }, 4000);
      return { keys: (r && r.keys) || [], shared };
    } catch {
      return { keys: lsList(prefix, shared), shared };
    }
  },
};

// In-App AI Runtime: lets built React apps invoke any configured LLM at runtime
const aiRuntime = {
  async complete(prompt: string, opts?: { system?: string; max_tokens?: number; provider?: string; json?: boolean }): Promise<string> {
    const r = await callHost("chartes:ai", {
      prompt: String(prompt || ""),
      system: opts?.system || "",
      max_tokens: opts?.max_tokens || 1200,
      provider: opts?.provider || "",
      json: !!opts?.json,
    }, 65000);
    return typeof r === "string" ? r : String(r?.text ?? "");
  },
  async json<T = any>(prompt: string, opts?: { system?: string; max_tokens?: number; provider?: string }): Promise<T> {
    const txt = await aiRuntime.complete(prompt, { ...opts, json: true });
    const clean = txt.replace(/^```(?:json)?\s*/i, "").replace(/\s*```$/, "").trim();
    return JSON.parse(clean) as T;
  },
};
(window as any).ai = aiRuntime;
(window as any).claude = aiRuntime;

// Full-Stack App Backend bridge: invokes this app's sandboxed server.mjs (+ persistent SQLite/JSON DB)
(window as any).backend = {
  async fetch(path: string, init?: { method?: string; body?: any; headers?: Record<string, string> }) {
    const r = await callHost("chartes:backend", {
      path: String(path || "/"),
      method: (init?.method || "GET").toUpperCase(),
      body: init?.body,
      headers: init?.headers || {},
    }, 15000);
    return r;
  },
  async json<T = any>(path: string, init?: { method?: string; body?: any; headers?: Record<string, string> }): Promise<T> {
    const r = await (window as any).backend.fetch(path, init);
    return (r && r.body !== undefined ? r.body : r) as T;
  },
};

(window as any).chartes = {
  sendMessage(text: string) {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage({ type: "chartes:message", text }, "*");
    }
  },
  requestFix(error: string, stack = "") {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage({ type: "chartes:fix-error", error, stack }, "*");
    }
  },
};

class ErrBoundary extends React.Component<
  { children: React.ReactNode },
  { err: any; showStack: boolean; fixing: boolean }
> {
  constructor(p: any) {
    super(p);
    this.state = { err: null, showStack: false, fixing: false };
  }
  static getDerivedStateFromError(err: any) {
    return { err, fixing: false };
  }
  componentDidMount() {
    window.addEventListener("error", this.onWinErr);
    window.addEventListener("unhandledrejection", this.onRej);
  }
  componentWillUnmount() {
    window.removeEventListener("error", this.onWinErr);
    window.removeEventListener("unhandledrejection", this.onRej);
  }
  onWinErr = (ev: ErrorEvent) => {
    if (!this.state.err && ev.error) this.setState({ err: ev.error, fixing: false });
  };
  onRej = (ev: PromiseRejectionEvent) => {
    if (!this.state.err && ev.reason && typeof ev.reason === "object" && "message" in ev.reason) {
      this.setState({ err: ev.reason, fixing: false });
    }
  };
  render() {
    if (this.state.err) {
      const msg = String(this.state.err?.message || this.state.err);
      const stack = String(this.state.err?.stack || "");
      return (
        <div className="min-h-screen flex items-center justify-center p-6 bg-background text-foreground">
          <div className="max-w-lg w-full rounded-xl border border-border bg-card p-6 shadow-lg space-y-4">
            <div className="flex items-start justify-between gap-3">
              <div>
                <div className="text-xs font-semibold uppercase tracking-wider text-destructive">App runtime error</div>
                <h2 className="text-base font-semibold mt-1 break-words">{msg}</h2>
              </div>
            </div>
            {stack && (
              <div>
                <button
                  type="button"
                  onClick={() => this.setState((s) => ({ showStack: !s.showStack }))}
                  className="text-xs text-muted-foreground hover:text-foreground underline"
                >
                  {this.state.showStack ? "Hide stack trace" : "Show stack trace"}
                </button>
                {this.state.showStack && (
                  <pre className="mt-2 p-3 rounded-lg bg-muted text-[11px] font-mono overflow-x-auto max-h-48 whitespace-pre-wrap">
                    {stack}
                  </pre>
                )}
              </div>
            )}
            <div className="flex items-center gap-2 pt-1">
              <button
                type="button"
                disabled={this.state.fixing}
                onClick={() => {
                  this.setState({ fixing: true });
                  (window as any).chartes.requestFix(msg, stack);
                }}
                className="px-3.5 py-2 rounded-lg text-xs font-semibold bg-primary text-primary-foreground hover:opacity-90 disabled:opacity-50"
              >
                {this.state.fixing ? "Sending to AI…" : "✨ Fix with AI"}
              </button>
              <button
                type="button"
                onClick={() => this.setState({ err: null, fixing: false })}
                className="px-3.5 py-2 rounded-lg text-xs font-medium border border-border hover:bg-accent"
              >
                Retry
              </button>
            </div>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <ErrBoundary>
      <App />
    </ErrBoundary>
  </React.StrictMode>
);

// Universal Contrast Guard: aligns shadcn surfaces when an app hardcodes light/dark canvas
// and guarantees WCAG >= 4.0:1 readable text contrast on every rendered element.
(function installContrastGuard() {
  if ((window as any).__chartesCGuard) return;
  (window as any).__chartesCGuard = 1;
  const st = document.createElement("style");
  st.id = "chartes-cguard-css";
  st.textContent =
    ':root[data-chartes-light-app="1"]{--background:45 26% 97%!important;--foreground:40 6% 12%!important;--card:0 0% 100%!important;--card-foreground:40 6% 12%!important;--popover:0 0% 100%!important;--popover-foreground:40 6% 12%!important;--secondary:42 18% 93%!important;--secondary-foreground:40 6% 15%!important;--muted:42 16% 93%!important;--muted-foreground:36 6% 42%!important;--border:36 12% 88%!important;--input:36 12% 86%!important}' +
    ':root[data-chartes-dark-app="1"]{--background:40 7% 10%!important;--foreground:42 18% 94%!important;--card:40 7% 13%!important;--card-foreground:42 18% 94%!important;--popover:40 7% 13%!important;--popover-foreground:42 18% 94%!important;--secondary:40 6% 18%!important;--secondary-foreground:42 18% 94%!important;--muted:40 6% 18%!important;--muted-foreground:38 7% 62%!important;--border:38 7% 22%!important;--input:38 7% 24%!important}';
  document.head.appendChild(st);
  const pCol = (s: string) => {
    const m = /rgba?\(\s*(\d+)[,\s]+(\d+)[,\s]+(\d+)(?:[,/\s]+([\d.]+))?/.exec(s || "");
    return m ? [+m[1], +m[2], +m[3], m[4] === undefined ? 1 : +m[4]] : null;
  };
  const lum = (c: number[]) => {
    const f = (v: number) => {
      const n = v / 255;
      return n <= 0.03928 ? n / 12.92 : Math.pow((n + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]);
  };
  const cr = (a: number[], b: number[]) => {
    const l1 = lum(a), l2 = lum(b);
    return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
  };
  const effBg = (el: Element) => {
    const layers: number[][] = [];
    let n: Element | null = el;
    while (n && n.nodeType === 1) {
      const c = pCol(getComputedStyle(n).backgroundColor);
      if (c && c[3] > 0.02) {
        layers.push(c);
        if (c[3] >= 0.98) break;
      }
      n = n.parentElement;
    }
    const dark = document.documentElement.classList.contains("dark");
    let out = dark ? [18, 18, 20, 1] : [250, 250, 250, 1];
    for (let i = layers.length - 1; i >= 0; i--) {
      const x = layers[i], a = x[3];
      out = [x[0] * a + out[0] * (1 - a), x[1] * a + out[1] * (1 - a), x[2] * a + out[2] * (1 - a), 1];
    }
    return out;
  };
  let tmr: any = 0;
  const run = () => {
    try {
      const html = document.documentElement;
      const root = document.querySelector("#root > *") || document.body.firstElementChild;
      html.removeAttribute("data-chartes-light-app");
      html.removeAttribute("data-chartes-dark-app");
      if (root && root.nodeType === 1) {
        const rc = pCol(getComputedStyle(root).backgroundColor);
        if (rc && rc[3] > 0.5) {
          const rl = lum(rc), isD = html.classList.contains("dark");
          if (isD && rl > 0.72) html.setAttribute("data-chartes-light-app", "1");
          else if (!isD && rl < 0.22) html.setAttribute("data-chartes-dark-app", "1");
        }
      }
      document.querySelectorAll("[data-chartes-cfix]").forEach((el) => {
        (el as HTMLElement).style.removeProperty("color");
        el.removeAttribute("data-chartes-cfix");
      });
      const all = document.body.querySelectorAll("h1,h2,h3,h4,h5,h6,p,span,div,td,th,button,a,label,li,strong,small,b");
      for (let i = 0; i < all.length; i++) {
        const el = all[i] as HTMLElement;
        let hasTxt = false;
        for (let j = 0; j < el.childNodes.length; j++) {
          if (el.childNodes[j].nodeType === 3 && (el.childNodes[j].nodeValue || "").trim()) {
            hasTxt = true; break;
          }
        }
        if (!hasTxt) continue;
        const cs = getComputedStyle(el);
        if (cs.visibility === "hidden" || cs.display === "none") continue;
        const fg = pCol(cs.color);
        if (!fg || fg[3] < 0.2) continue;
        const bg = effBg(el);
        if (cr(fg, bg) < 4.0) {
          el.style.setProperty("color", lum(bg) < 0.36 ? "#F4F4F5" : "#18181B", "important");
          el.setAttribute("data-chartes-cfix", "1");
        }
      }
    } catch {}
  };
  const sched = () => { clearTimeout(tmr); tmr = setTimeout(run, 60); };
  window.addEventListener("load", () => { run(); setTimeout(run, 220); });
  window.addEventListener("message", (e) => {
    if (e?.data && (e.data.type === "chartes:theme" || e.data.type === "chartes:style")) setTimeout(run, 40);
  });
  new MutationObserver(sched).observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["class", "style"] });
  setTimeout(run, 80);
})();
