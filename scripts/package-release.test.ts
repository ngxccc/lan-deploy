import { describe, expect, it } from "bun:test";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const REPO_ROOT = path.resolve(import.meta.dir, "..");
const SCRIPT_PATH = path.join(REPO_ROOT, "scripts", "package-release.sh");

const REQUIRED_BUNDLE_FILES = [
  "lan-deploy.exe",
  "bin/lan-deploy-agent.exe",
  "dist/lan-deploy",
  "bootassets/linux/initramfs.cpio.zst",
  "bootassets/linux/vmlinuz",
  "bootassets/bcd/bcd_uefi.template",
  "bootassets/bcd/bcd_legacy.template",
  "bootassets/pxe/shimx64.efi",
  "bootassets/pxe/grubx64.efi",
  "bootassets/pxe/undionly.kpxe",
  "bootassets/pxe/ipxe.efi",
  "bootassets/pxe/wimboot",
];

function createFixtureBundle(tmpDir: string): string {
  const bundleDir = path.join(tmpDir, "bundle");
  for (const rel of REQUIRED_BUNDLE_FILES) {
    const full = path.join(bundleDir, rel);
    fs.mkdirSync(path.dirname(full), { recursive: true });
    fs.writeFileSync(full, `dummy-${rel}\n`);
  }
  return bundleDir;
}

function writeFakeBin(binDir: string, name: string, scriptBody: string): void {
  fs.mkdirSync(binDir, { recursive: true });
  const binPath = path.join(binDir, name);
  fs.writeFileSync(binPath, `#!/usr/bin/env bash\nset -euo pipefail\n${scriptBody}\n`, {
    mode: 0o755,
  });
}

function writeFakeZip(binDir: string): void {
  writeFakeBin(binDir, "zip", `printf 'dummy-zip\\n' > "$2"`);
}

describe("scripts/package-release.sh", () => {
  it("retries per-file upload on transient HTTP 500 and updates metadata last", () => {
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "pkg-release-retry-"));
    try {
      const bundleDir = createFixtureBundle(tmpDir);
      const outDir = path.join(tmpDir, "out");
      const binDir = path.join(tmpDir, "bin");
      const stateDir = path.join(tmpDir, "state");
      const logFile = path.join(tmpDir, "gh.log");
      const notesFile = path.join(tmpDir, "notes.md");
      fs.mkdirSync(stateDir, { recursive: true });

      writeFakeZip(binDir);
      writeFakeBin(
        binDir,
        "gh",
        `
echo "$*" >> "${logFile}"
sub="$1 $2"
case "$sub" in
  "release view")
    if [[ "$*" == *"--json assets"* ]]; then
      ls -1 "${stateDir}/assets"
      exit 0
    fi
    exit 0
    ;;
  "release download")
    exit 1
    ;;
  "release upload")
    asset="$4"
    mkdir -p "${stateDir}/assets"
    if [[ "$asset" == "lan-deploy.exe" ]]; then
      count_file="${stateDir}/lan-deploy.exe.attempts"
      n=0
      [[ -f "$count_file" ]] && n="$(cat "$count_file")"
      n=$((n + 1))
      echo "$n" > "$count_file"
      if [[ "$n" -le 2 ]]; then
        echo "HTTP 500 (simulated transient failure)" >&2
        exit 1
      fi
    fi
    touch "${stateDir}/assets/$asset"
    exit 0
    ;;
  "release edit")
    exit 0
    ;;
  *)
    echo "unexpected gh invocation: $*" >&2
    exit 1
    ;;
esac
`,
      );

      const proc = Bun.spawnSync(
        [
          "bash",
          SCRIPT_PATH,
          "--bundle-dir",
          bundleDir,
          "--out-dir",
          outDir,
          "--notes-out",
          notesFile,
          "--publish",
          "--repo",
          "ngxccc/lan-deploy",
          "--tag",
          "latest",
          "--sha",
          "abcdef1234567890",
        ],
        {
          env: {
            ...process.env,
            PATH: `${binDir}:${process.env.PATH ?? ""}`,
            UPLOAD_MAX_ATTEMPTS: "4",
            UPLOAD_RETRY_DELAY: "0",
          },
          stdout: "pipe",
          stderr: "pipe",
        },
      );

      expect(proc.exitCode).toBe(0);
      const stderr = proc.stderr.toString();
      expect(stderr).toContain("WARN: upload asset 'lan-deploy.exe' failed (attempt 1/4)");
      expect(stderr).toContain("WARN: upload asset 'lan-deploy.exe' failed (attempt 2/4)");

      const lines = fs.readFileSync(logFile, "utf8").trim().split("\n");
      const uploadLines = lines.filter((l) => l.startsWith("release upload "));
      // 15 unique assets (13 in ASSETS + release-manifest.json + SHA256SUMS.txt) + 2 failed retries for lan-deploy.exe = 17
      expect(uploadLines.length).toBe(17);
      expect(uploadLines[uploadLines.length - 1]).toContain(" SHA256SUMS.txt ");
      expect(lines[lines.length - 1]).toStartWith("release edit latest ");
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });

  it("fails loudly if post-upload verification detects a missing asset", () => {
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "pkg-release-verify-"));
    try {
      const bundleDir = createFixtureBundle(tmpDir);
      const outDir = path.join(tmpDir, "out");
      const binDir = path.join(tmpDir, "bin");
      const stateDir = path.join(tmpDir, "state");
      const notesFile = path.join(tmpDir, "notes.md");
      fs.mkdirSync(stateDir, { recursive: true });

      writeFakeZip(binDir);
      writeFakeBin(
        binDir,
        "gh",
        `
sub="$1 $2"
case "$sub" in
  "release view")
    if [[ "$*" == *"--json assets"* ]]; then
      ls -1 "${stateDir}/assets"
      exit 0
    fi
    exit 0
    ;;
  "release download")
    exit 1
    ;;
  "release upload")
    asset="$4"
    mkdir -p "${stateDir}/assets"
    if [[ "$asset" != "lan-deploy.exe" ]]; then
      touch "${stateDir}/assets/$asset"
    fi
    exit 0
    ;;
  "release edit")
    exit 0
    ;;
esac
`,
      );

      const proc = Bun.spawnSync(
        [
          "bash",
          SCRIPT_PATH,
          "--bundle-dir",
          bundleDir,
          "--out-dir",
          outDir,
          "--notes-out",
          notesFile,
          "--publish",
          "--repo",
          "ngxccc/lan-deploy",
          "--tag",
          "latest",
          "--sha",
          "abcdef1234567890",
        ],
        {
          env: {
            ...process.env,
            PATH: `${binDir}:${process.env.PATH ?? ""}`,
            UPLOAD_MAX_ATTEMPTS: "2",
            UPLOAD_RETRY_DELAY: "0",
          },
          stdout: "pipe",
          stderr: "pipe",
        },
      );

      expect(proc.exitCode).not.toBe(0);
      expect(proc.stderr.toString()).toContain("missing expected asset(s) after upload: lan-deploy.exe");
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });
});
