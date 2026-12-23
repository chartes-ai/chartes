import fs from "fs";
import path from "path";
import crypto from "crypto";
import { execSync } from "child_process";

const [, , inFile, outFile] = process.argv;
if (!inFile || !outFile) {
  console.error("usage: build-react.mjs <in.tsx|manifest.json> <out.html>");
  process.exit(2);
}

const studio = process.env.CHARTES_REACT_STUDIO || "/opt/chartes-runtime/react-studio";
const workDir = path.join(path.dirname(outFile), "ws");
const outDir = path.join(path.dirname(outFile), "dist");
fs.mkdirSync(workDir, { recursive: true });

// Copy lightweight config/source skeleton into isolated temp workspace (never mutates shared studio/src)
for (const entry of ["index.html", "tsconfig.json", "vite.config.ts", "tailwind.config.js", "postcss.config.js", "package.json"]) {
  const srcP = path.join(studio, entry);
  if (fs.existsSync(srcP)) fs.copyFileSync(srcP, path.join(workDir, entry));
}
fs.cpSync(path.join(studio, "src"), path.join(workDir, "src"), { recursive: true });

let entryCode = "";
let extraFiles = {};
if (inFile.endsWith(".json")) {
  const manifest = JSON.parse(fs.readFileSync(inFile, "utf8"));
  entryCode = String(manifest.entry || "");
  if (manifest.files && typeof manifest.files === "object") extraFiles = manifest.files;
} else {
  entryCode = fs.readFileSync(inFile, "utf8");
}

// Write multi-file project sources safely under workDir/src
const safeRel = (p) => {
  const clean = path.posix.normalize(String(p || "").replace(/\\/g, "/")).replace(/^(\.\/)+/, "");
  if (!clean || clean === "." || clean.startsWith("/") || clean.startsWith("..")) return "";
  return clean;
};

let requestedDeps = {};
for (const [rawName, content] of Object.entries(extraFiles)) {
  const rel = safeRel(rawName);
  if (!rel) continue;
  if (rel === "server.mjs" || rel === "api/server.mjs") continue; // backend file, not bundled into browser
  if (rel === "package.json") {
    try {
      const pkg = JSON.parse(String(content));
      if (pkg && pkg.dependencies && typeof pkg.dependencies === "object") requestedDeps = pkg.dependencies;
    } catch {}
    continue;
  }
  const targetRel = rel.startsWith("src/") ? rel : path.posix.join("src", rel);
  const full = path.join(workDir, targetRel);
  fs.mkdirSync(path.dirname(full), { recursive: true });
  fs.writeFileSync(full, String(content), "utf8");
}
if (entryCode.trim()) {
  fs.writeFileSync(path.join(workDir, "src", "App.tsx"), entryCode, "utf8");
}

// Resolve base node_modules + optional cached extra npm packages
const baseNM = path.join(studio, "node_modules");
const basePkg = JSON.parse(fs.readFileSync(path.join(studio, "package.json"), "utf8"));
const baseDeps = { ...(basePkg.dependencies || {}), ...(basePkg.devDependencies || {}) };
const missingDeps = {};
for (const [k, v] of Object.entries(requestedDeps)) {
  if (!baseDeps[k] && /^[a-z0-9@/_.-]+$/i.test(k)) {
    missingDeps[k] = String(v || "latest");
  }
}

let nodePathEnv = baseNM;
fs.symlinkSync(baseNM, path.join(workDir, "node_modules"), "dir");

if (Object.keys(missingDeps).length > 0) {
  const cacheRoot = process.env.CHARTES_NPM_CACHE || "/var/cache/chartes-npm";
  const hash = crypto.createHash("sha256").update(JSON.stringify(Object.entries(missingDeps).sort())).digest("hex").slice(0, 16);
  const pkgDir = path.join(cacheRoot, hash);
  const extraNM = path.join(pkgDir, "node_modules");
  if (!fs.existsSync(extraNM)) {
    fs.mkdirSync(pkgDir, { recursive: true });
    fs.writeFileSync(path.join(pkgDir, "package.json"), JSON.stringify({ name: "chartes-extra", private: true, dependencies: missingDeps }, null, 2));
    execSync("npm install --no-audit --no-fund --prefer-offline", { cwd: pkgDir, stdio: "pipe", timeout: 60000 });
  }
  // Merge symlinked workspace node_modules so Vite resolves both base + extra packages seamlessly
  fs.unlinkSync(path.join(workDir, "node_modules"));
  const mergedNM = path.join(workDir, "node_modules");
  fs.mkdirSync(mergedNM, { recursive: true });
  for (const dir of [baseNM, extraNM]) {
    for (const item of fs.readdirSync(dir)) {
      if (item.startsWith("@")) {
        const scDir = path.join(mergedNM, item);
        fs.mkdirSync(scDir, { recursive: true });
        for (const sub of fs.readdirSync(path.join(dir, item))) {
          const dst = path.join(scDir, sub);
          if (!fs.existsSync(dst)) fs.symlinkSync(path.join(dir, item, sub), dst, "dir");
        }
      } else {
        const dst = path.join(mergedNM, item);
        if (!fs.existsSync(dst)) fs.symlinkSync(path.join(dir, item), dst, "dir");
      }
    }
  }
  nodePathEnv = `${mergedNM}:${baseNM}:${extraNM}`;
}

execSync(path.join(baseNM, ".bin", "vite") + " build", {
  cwd: workDir,
  env: { ...process.env, OUT_DIR: outDir, NODE_PATH: nodePathEnv },
  stdio: "pipe",
});
fs.copyFileSync(path.join(outDir, "index.html"), outFile);
