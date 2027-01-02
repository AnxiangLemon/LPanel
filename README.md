<div align="center">

# LPanel

**A single-file panel for running the programs on one server — supervise, watch and update them from any browser.**

[![Release](https://img.shields.io/github/v/release/AnxiangLemon/LPanel?label=release)](https://github.com/AnxiangLemon/LPanel/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Platforms](https://img.shields.io/badge/platform-Windows%20x64%20%7C%20Linux%20x64%20%7C%20Linux%20ARM64-lightgrey)

**English** · [简体中文](README.zh-CN.md)

</div>

---

Run one program on your server, then open a browser on your computer or phone to manage the other programs on that machine. Keep them running, read their logs and resource usage, start and stop them remotely, and deploy or roll back versions.

## Highlights

- **One file per platform.** No Docker, database, Nginx or Node.js needed to run the panel.
- **Light.** The panel itself uses about 20 MB of memory.
- **Out of the way.** Restarting, upgrading or crashing the panel never stops the programs it manages.
- **Restart updates by default.** LPanel waits for the old version to exit before starting the new one. If startup or readiness checks fail, it tries to restore the previous version automatically. Sites that can run two copies at once can opt into zero-downtime updates.
- **Watch-only mode.** For programs managed elsewhere (Redis, for example): see status and logs without the panel ever starting, stopping or reconfiguring them.

> [!NOTE]
> The web interface is in Chinese, with English subtitles on each section. This guide gives the Chinese label followed by its meaning, for example **添加项目** (Add project).

## Contents

- [Download](#download)
- [Quick start: Windows](#quick-start-windows) · [Quick start: Linux](#quick-start-linux)
- [What's in the folder](#whats-in-the-folder)
- [Management modes](#management-modes)
- [Adding a program or website](#adding-a-program-or-website) · [Releases and rollbacks](#releases-and-rollbacks)
- [Zero-downtime updates](#zero-downtime-updates) · [Using it behind Nginx](#using-it-behind-nginx)
- [Remote access](#remote-access) · [Upgrading the panel](#upgrading-the-panel)
- [FAQ](#faq) · [Building from source](#building-from-source) · [Test results](#test-results)

## Download

Get the latest version from [GitHub Releases](https://github.com/AnxiangLemon/LPanel/releases/latest). Pick the archive for your server, unpack it and run the program inside. `SHA256SUMS.txt` lists the checksum of every archive.

| Server | Archive | Program |
|---|---|---|
| Windows x64 | `…-windows-amd64.zip` | `LPanel.exe` |
| Linux x64 | `…-linux-amd64.tar.gz` | `LPanel` |
| Linux ARM64 | `…-linux-arm64.tar.gz` | `LPanel-arm64` |

## Quick start: Windows

1. Create a folder such as `D:\LPanel` and put `LPanel.exe` in it.
2. Run `LPanel.exe`. The first run creates `config.toml` in the same folder.
3. In a browser **on the server itself**, open `http://127.0.0.1:17880` and set an administrator password (at least 6 characters). You can also run `LPanel.exe passwd` on the server.
4. Click **添加项目** (Add project). Choose **托管程序** (Managed program) for programs and websites, or **只看不动** (Watch only) to monitor a program managed elsewhere. Leave the working folder empty to use the program's own folder.

To start the panel with Windows, quit the panel if you started it by hand, then run these in PowerShell as administrator:

```powershell
D:\LPanel\LPanel.exe service install
D:\LPanel\LPanel.exe service start
```

This registers two services: `LPanel` (starts at boot, recovers after a crash) and `LPanelGate` (the traffic gate, started by the panel when needed). Under the service, managed programs run as the SYSTEM account.

## Quick start: Linux

For an x64 server with systemd (Ubuntu shown). On ARM64, replace `sudo cp LPanel /opt/lpanel/` in the first line with `sudo cp LPanel-arm64 /opt/lpanel/LPanel`.

```sh
sudo mkdir -p /opt/lpanel && sudo cp LPanel /opt/lpanel/ && sudo chmod +x /opt/lpanel/LPanel
sudo /opt/lpanel/LPanel service install
sudo /opt/lpanel/LPanel passwd
sudo /opt/lpanel/LPanel service start
```

The panel listens on `http://127.0.0.1:17880`. To manage it from another computer, set up [remote access](#remote-access) first. The service uses `KillMode=process`, so projects keep running when the panel stops or restarts. The generated systemd service runs as root.

**Optional Linux account per project.** Under **启动设置** (Startup), enter an existing username or UID and optionally a group name or GID. The group defaults to the user's primary group. In `projects.toml`, these are `user` and `group` under `[project.linux]`. Leave both blank to inherit the panel's identity. The panel needs permission to switch accounts. Restart the project to apply a change and check the actual user in the project overview.

When changing UID, LPanel supplies a basic `PATH`, the account's `HOME`, `USER` and `LOGNAME`, and any environment variables set on the project. Add other required variables explicitly. The account needs access to the working directory and its parents, permission to execute the program and read access to its dependencies. Grant write access to the application's data directories separately. LPanel does not change directory ownership.

## What's in the folder

| Path | Contents |
|---|---|
| `LPanel.exe` / `LPanel` | The panel for this platform |
| `config.toml` | Listen address, remote permissions, certificate, trusted proxies, log sizes. Edited by hand only; restart the panel to apply |
| `projects.toml` | The registered projects. Saving from the web page also keeps a `.bak` |
| `data/` | Password, sessions, run state and the audit log. Readable only by administrators and the current account |
| `logs/` | Console output of each project, plus the panel's and gate's own logs |
| `releases/` | Versions of managed programs and websites. The last 3 per project are kept by default |
| `bin/` | A separate copy of the gate, so upgrading the panel never finds it in use |

Removing a project keeps its program files, logs and uploaded versions.

Console log rotation runs in the background. To set a combined budget, add `max_total_mb = 512` under the existing `[logs]` section in `config.toml`. The default is `0` (unlimited). Only registered projects with console capture enabled count. The oldest numbered archives go first. Active files, external logs and the panel and gate logs are never removed by this budget. Active files alone may exceed it. Rotation catches up with concurrent writes, but lines written between the last copy and truncation can still be lost. For lossless retention, let the application rotate its own log files and add those files to the project.

## Management modes

| Mode | For | What the panel does |
|---|---|---|
| **Guard** (守护) | Services that must stay up | Restarts them when they exit: after 1 s, doubling up to 60 s; after 10 failures in a row, every 5 minutes |
| **Manual** (手动) | Programs you run now and then | You start and stop them; no restart on exit |
| **Watch only** (只看不动) | Programs managed by something else, such as Redis | Only checks the port or a page, and reads usage and logs |

A few fixed rules:

- A project you stopped stays stopped after the panel or the server restarts.
- Select **停止重试** (Stop retrying) in the project list to cancel a pending start. You can also edit or remove a project while it retries. Guard uses the new settings on the next attempt. Switching to Manual or Watch only cancels retries.
- A failed check during regular operation only raises a warning. During deployment, readiness checks determine whether to accept the new version.
- To stop a program, the panel sends Ctrl+C (SIGTERM on Linux) or writes a stop file. You can confirm **强制结束** (Force stop) while waiting for exit, after a timeout or if the notification fails. You can also force a stop directly from the project page. Check the PID first, as unsaved work may be lost. During zero-downtime updates only, a candidate that fails its checks or is cancelled before taking traffic is forced to exit 15 seconds after being asked.
- Guard pauses after three consecutive port conflicts. Automatic retries never terminate the listener. You can free the port or change the settings, then choose **立即重试** (Retry now) or **启动** (Start). **标为已停止** (Mark stopped) only clears the warning.
- With permission to change projects, you can review the listener’s full executable path, PID and port in the project list or details. If it is safe to interrupt the program, select **结束占用并启动** (End listener and start) and confirm. LPanel verifies the process identity and port again, force-stops only the confirmed process, then starts the project once the port is free. **Unsaved data may be lost.**
- A change of listener requires a fresh confirmation. LPanel blocks termination and explains why if it cannot verify a unique listener and full path, if the OS lacks the required support (such as `pidfd` on Linux), or if the listener is identified as belonging to the panel, the gate or another project.
- For projects that listen directly on a port, if a launcher exits with children still running, the panel allows up to 10 seconds for a single verified child to bind the port. It can then manage that child. On Linux, the panel checks the session and the reserved environment variable `LPANEL_RUN_ID`. Programs that detach or clear their environment may need to be configured to run in the foreground.

### Everyday controls

- Press `/` in the project list to search by name, port, PID or executable filename. Combine terms such as `orders 8080`. With one result, press Enter to open it. Returning to the list restores the search, filters, sort order and scroll position within the session.
- System stats start collapsed on phones. Use **展开概览** (Expand overview) to show them. The browser remembers separate preferences for narrow and wide screens.
- Press `Ctrl+S` or `⌘S` inside the project form to save. Validation opens the relevant section and focuses the field that needs attention. When editing a project, **还原修改** (Revert edits) restores the last saved settings.
- Scroll up in a log to pause following it. Select **回到底部** (Jump to bottom) or focus the log and press `End` to resume. Press `Esc` to leave search results. The **项目记录** (Project history) link on the overview opens the audit log for that project.

## Adding a program or website

Under **添加项目** (Add project), choose **托管程序** (Managed program). Enter the executable path, such as `D:\apps\site.exe` on Windows or `/opt/site/site` on Linux. The name is filled in for you and the working folder defaults to the program's folder. Choose **守护** (Guard) or **手动** (Manual), save, then click **启动** (Start).

**重启更新** (Restart update) is the default. Keep the program's usual arguments and fixed port. This needs no traffic gate or `{{port}}` placeholder. Programs without a listener can leave the port blank. For a website, enter the actual port and choose HTTP under **健康检查** (Health). Set **检查页面** (Check page) to a readiness path such as `/ready`. LPanel expects HTTP 200 by default and does not follow redirects. A port check alone can pass even if the site returns 503.

**Existing projects need no reconfiguration.** Programs and websites keep their management mode, startup settings and health checks. Use the **更新** (Update) page directly. Sites with zero-downtime updates enabled keep that behavior. Watch-only projects remain under external management.

## Releases and rollbacks

1. Open the project's **更新** (Update) page and check the server's OS and architecture. Choose a single program file, ZIP, 7z, `.tar.gz` or `.tgz` (2 GiB per upload, 4 GiB of extracted files), add an optional note and click **上传** (Upload). See [Release files and preflight checks](#release-files-and-preflight-checks) for archive layouts.
2. Click **切换到这个版本** (Switch to this version) in the version list. Uploading the same file again reuses the existing version. **Uploading alone leaves the running program untouched.**
3. To roll back, pick an earlier version and click **回退到这个版本** (Roll back to this version). Picking a version while the project is stopped starts it. **Changes to shared configuration and databases survive a rollback.**

### Restart updates (default)

1. Once preflight checks pass, LPanel asks the old version to exit. It waits for that process to exit before starting the new version. **Expect a brief interruption.** Existing connections may drop. The panel and server keep running.
2. The new version must pass the configured HTTP or TCP check within the startup limit (60 seconds by default). Without a check, LPanel verifies only that the process stays alive. It cannot tell whether the application is ready.
3. If startup or readiness checks fail, LPanel confirms that the new process has exited, then tries to restart the previous version automatically. If it cannot verify that a process has exited, it pauses and reports the problem without forcing an exit or starting another copy. If the project was stopped before deployment, a failed update restores the previous selection and leaves it stopped.

Until the first switch, LPanel starts the registered executable. On the first update it imports the original program into the version history if available, so you can roll back manually. Only the main program is imported. Keep a complete archive if the original depends on files next to the executable. After a successful switch, starts and restarts use the selected release directory. The original file stays untouched.

In `projects.toml`, omit `[project.update]` or set `enabled = false` for restart updates. Set `enabled = true` only for [zero-downtime updates](#zero-downtime-updates). See the [LPanel setup guide](docs/lpanel-integration.md) (in Chinese).

### Release files and preflight checks

A single file takes the registered program name. Use an unencrypted, single-volume archive with the program at its root or in its only top-level folder. The panel prefers the registered filename and can rename a single candidate automatically. If the archive contains multiple candidates, give the main program its registered name before packaging.

If those locations contain no candidate, LPanel looks in `bin/` or `<top-level folder>/bin/`. It prefers the exact registered filename, then tries the same name with the host platform suffix. For example, a program registered as `app` on Linux x64 can ship as `bin/app-linux-amd64`. In this case **only the contents of `bin/` are imported**. They become the root of the release, so include any required assets inside `bin/`.

LPanel stores and runs each version in `releases/<project ID>/<version ID>/`. All versions use the project's working directory, which defaults to the original program's folder. Programs that read configuration from the working directory share that file. If your program looks for configuration next to the executable, include it in each archive.

By default the panel keeps the 3 most recent versions, including unused uploads, plus the current version, the previous one and any files still in use.

On Linux or in CI, put the program and its assets in `dist/`, then run `tar -czf site.tar.gz -C dist .`. Include regular files and directories only. Links are rejected. Linux preserves execute bits on helper programs. LPanel checks space on the release volume during upload and extraction, when both the archive and the extracted files need space.

**Check the platform before uploading.** The **更新** (Update) page shows Windows or Linux, x64 or ARM64. The panel reads the program header on first import, upload, reuse and switch, and refuses a program built for another OS or a clearly incompatible architecture. Older versions without a recorded platform can still be chosen and are checked before switching. Scripts, 32-bit compatibility layers, runtimes and other dependencies are only proven by actually starting and passing the readiness check.

Before a switch or rollback, the confirmation shows CPU usage, available memory and free disk space. Resource pressure raises a warning. A full release volume, an incompatible program or failed permission checks block deployment. On Linux the check includes the script interpreter or ELF loader. Startup and readiness checks still determine whether the rest of the runtime works.

Under **更新设置** (Update settings), adjust the number of versions to keep and the startup limit. Optionally list one path per line under **必需文件** (Required files), relative to the release directory. The equivalent settings under `[project.update]` are `keep = 3`, `start_timeout = 60` and `required_files = ["static/index.html"]`. Check that the current and fallback versions both have these files.

**Changing Redis instances or databases.** Save the application's new connection settings, click **清除** (Clear) under **更新 → 数据标识** (Update → Data marker), then restart the project or switch versions. Clearing the marker leaves the current process connected and prevents its checks from restoring the marker, even after a panel restart. The next launch omits `args_if_saved`. LPanel records the marker returned by the new process once its check passes and, for a rolling update, the switch succeeds.

## Zero-downtime updates

For sites that can run two copies at once on different ports, set **更新方式** (Update method) to **平滑更新** (Zero-downtime update). Enter the fixed port visitors use, then choose how to pass the program its port. Free the fixed port before switching an existing site over. Expect a brief interruption on first setup.

| How the site is normally started | Choose under **程序端口** (Program port) |
|---|---|
| With `--port=8080` | 使用 --port 参数 (the `--port` argument) |
| Reads the port from the `PORT` variable | 使用 PORT 环境变量 (the `PORT` variable) |
| Some other argument or variable | Enter it yourself, e.g. `APP_PORT={{port}}` under the launch settings' environment |

The panel replaces `{{port}}` with the internal port picked for that run. For a public port of 8080 it suggests 8081 and 8082. Make sure both are free. The public port of a zero-downtime site accepts only local connections by default. Tick **允许其他电脑访问这个端口** (Allow other computers to reach this port) if others must connect to it directly.

For older sites that only check the port, click **改用网页检查** (Use a page check) in the project settings, confirm the path and save. Restart a running project during a quiet period to apply that change.

The following guides are in Chinese.

- **Adapting a project with AI?** Give your coding assistant the [standalone AI instructions](docs/AI-INTEGRATION.md). Include the [LPanel setup guide](docs/lpanel-integration.md) if you also want a panel configuration.
- **Building or reviewing an app?** Use the [application requirements](docs/smooth-update-spec.md) to check port selection, readiness, graceful shutdown and compatibility between versions.
- **Ready to deploy?** Follow the [LPanel setup guide](docs/lpanel-integration.md) for the web form, a complete `projects.toml` example and first deployment steps.

### What happens during a switch

The port clients use (for example 8080) is held by the traffic gate, while the program alternates between two internal ports (for example 8081 and 8082):

1. The new version starts on the free port; the old one keeps serving.
2. The new version must pass the readiness check 3 times in a row within the start limit (60 s by default). If a data marker is configured, the markers of both versions are compared too.
3. New requests go to the new version. With the default page check, the panel then confirms through the public port that the new version is the one answering.
4. Once the old version has finished its HTTP requests, or the wait limit is reached, the panel asks it to exit.

If a check fails before the switch, the old version keeps serving. If confirmation fails after the switch, the panel tries to send new requests back to the old version while it is still running. If that succeeds, the new version gets time to finish requests it already accepted.

- **Large uploads or downloads.** Under **设置 → 更新设置 → 等待请求完成** (Settings → Update settings → Wait for requests) pick 30 s (default), 2 min or 5 min, or enter 1–3600 s. Both directions of a switch share this limit. A version is asked to exit as soon as its requests finish. Longer requests may still be cut off. For slow-starting versions, change **新版启动时限** (Start limit). Both settings apply from the next update without a restart.
- A version waiting to exit holds its internal port; the next update can start once it is gone. If the panel cannot tell where traffic goes, it keeps both processes and pauses releases: check the gate and process permissions, then restart the panel.
- The first automatic import for zero-downtime updates copies only the registered program. For multi-file releases, upload the complete archive and select it before starting. After import, you may delete the original executable as long as the selected release is intact. Keep the registered path, filename and working directory. Provide a file at the registered path if changing the program name or disabling zero-downtime updates.
- Your site handles its own login state, static-asset compatibility, database migrations and de-duplication of background jobs. Long-lived connections such as WebSockets may drop; the application reconnects and catches up.

### Running the program independently

Only projects using zero-downtime updates can sync the main program back to the original path. Under **设置 → 更新设置** (Settings → Update settings), enable **同步到原程序路径** (`sync_exe = true`, off by default). Saving settings leaves the original file alone.

- **Sync now**. On the **更新** page, find **原程序同步**, click **立即同步当前版本** and confirm the version and destination. This replaces or recreates the original program with the version serving traffic, even if newer uploads exist. It requires permission to change the project. Wait for any startup or switch to finish. No new upload, deployment or restart is needed.
- **Automatic sync**. Each successful switch or rollback copies the program to the original path. If you select another version while stopped, copying waits until the version passes its checks and receives traffic. Importing the original program, uploading a file or restarting the project leaves the original path alone.

Check the sync result on the **更新** page before launching the standalone copy. Only the main program is copied. Keep the required configuration, libraries and resources available, check execute permissions for the standalone account and supply any arguments and environment variables the program needs. To take over from the panel, stop the managed project first and check that its port is free. If a locked file or a permissions error prevents copying, the deployed site keeps serving. Resolve the issue and click **重试同步** to retry.

### Example configuration

Skip this if you add projects from the web page. After editing `projects.toml` by hand, restart the panel. This example assumes the site accepts `--port` and its home page requires no login and returns 200 only when the site is ready. If your readiness endpoint is `/ready`, change `path` below to `"/ready"`.

```toml
[[project]]
id = "site"
name = "Example site"
mode = "guard"
exe = '/opt/site/site'              # on Windows: 'D:\apps\site.exe'
args = ["--port={{port}}"]
port = 8080
auto_start = true

[project.health]
type = "http"
path = "/"
status = 200

[project.update]
enabled = true
slots = [8081, 8082]
start_timeout = 60
drain_timeout = 30
```

If the program reads an environment variable, replace the `args` line with `env = { PORT = "{{port}}" }`. When configuring zero-downtime updates by hand, include `[project.health]` explicitly. Without it, releases only check the port. Response-body checks, stop files and data markers can be set in the web form under **健康检查设置** (Health settings), **停止方式** (Stop) and **更新设置** (Update settings).

### Using it behind Nginx

Keep Nginx for domains, HTTPS and sharing ports 80/443 between sites. The LPanel gate maps one port to one program, so do not give a project a public port Nginx already uses. Point Nginx at the project's public port instead:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;          # the project's public port
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_http_version 1.1;                     # these three lines are for WebSocket
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
}
```

By default the gate trusts `X-Forwarded-For`, `X-Forwarded-Proto`, `X-Forwarded-Host` and `Forwarded` from the local machine (`127.0.0.1`, `::1`). It appends the proxy's own address to `X-Forwarded-For` before passing the request on, so the visitor is the last address in that header that is not a proxy. From any other source these headers are replaced with what the gate actually sees, so visitors cannot forge them.

If Nginx runs on another machine, add its address to `config.toml` and restart the panel:

```toml
[gate]
trusted_proxies = ["127.0.0.1", "::1", "10.0.0.5"]   # [] trusts nobody
```

The restarted panel hands the new list to the running gate without interrupting traffic. Trusted proxies require gate v2 or later. If the gate is still on v1, restart the gate when traffic is low, then restart the panel to apply the proxy list.

> [!WARNING]
> If a tunnel such as frp runs on the same machine and forwards straight to the public port, outside visitors also appear to come from the local machine. In that case set `trusted_proxies = []`, or have the tunnel forward to Nginx instead.

## Remote access

By default the panel only accepts connections from the server itself. To use it from another computer or phone, edit `config.toml` and restart the panel (projects keep running):

```toml
[web]
listen = "0.0.0.0:17880"           # listen on all interfaces
allow_ips = ["192.168.1.0/24"]     # allowed sources; empty means any
allow_remote_changes = false       # may remote users add projects, change commands, upload versions?
tls_cert = ""                      # certificate and key paths enable HTTPS
tls_key = ""
```

With `allow_remote_changes = false`, remote users can still start, stop and restart projects, read logs, and switch between versions already uploaded. Port conflict warnings hide the full path from remote users, and **结束占用并启动** (End listener and start) is available only on the server itself.

> [!CAUTION]
> Plain HTTP is not encrypted. Use remote access only on a private network or VPN, or configure `tls_cert` and `tls_key`. With remote changes on, the panel password is enough to run any program on the server.

## Upgrading the panel

Stop the panel, replace only the program file — keep the configuration and data in the folder — and start it again. Projects and the gate keep running, and the panel takes them over when it starts.

```powershell
D:\LPanel\LPanel.exe service stop
# replace LPanel.exe, then:
D:\LPanel\LPanel.exe service start
```

If only `config.toml` changed, one command is enough:

```powershell
D:\LPanel\LPanel.exe service restart
```

On Linux use `sudo /opt/lpanel/LPanel service stop` and `sudo /opt/lpanel/LPanel service start`, and make sure the new file is still executable.

The gate runs independently and has its own version. A panel-only upgrade requires no gate restart. Settings prompts you only when the bundled gate is newer than the running one. If prompted, click **重启流量入口** (Restart gate) when traffic is low. This briefly interrupts access and may drop open connections.

Refresh any open Settings tabs after upgrading. If the panel cannot identify the exact version of an older development gate, it displays the original build label.

## FAQ

<details>
<summary><b>I forgot the password</b></summary>

Run `LPanel passwd` on the server. Every signed-in browser has to sign in again.
</details>

<details>
<summary><b>A project keeps restarting</b></summary>

Read its console output on the **日志** (Logs) page. The project list shows the exit code and the time of the next attempt.
</details>

<details>
<summary><b>A project shows “待确认” (Unconfirmed)</b></summary>

Check the process identity, its permissions and the state of the gate. The panel never kills a process it cannot identify.
</details>

<details>
<summary><b>Log search does not find older lines</b></summary>

Search covers at most the last 64 MiB of a file and returns the latest 1000 matches. Download the log for anything older. If reading fails, retry on the same page.
</details>

<details>
<summary><b>Removing the services</b></summary>

Run `LPanel service uninstall`; running projects are not affected. If the gate service is running you will be asked to add `--force`: that stops the gate, and the public ports of zero-downtime projects stay down until the panel starts again.
</details>

- Never let two tools supervise the same program (for example Task Scheduler and LPanel), or it will be started twice.
- Uploads interrupted by a forced stop or power loss are cleaned up at the next start.

## Building from source

Requires Go 1.27 and Node.js 22.12 or later. The build script compiles the web page, then embeds it into the panel.

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build.ps1 -Version 0.0.2
```

On Ubuntu: `sh scripts/build.sh 0.0.2`. Output goes to `build/`: `LPanel.exe` (Windows) and `LPanel` (Linux). For Linux ARM64 add `-Arm64` on Windows, or use `ARM64=1 sh scripts/build.sh 0.0.2` on Ubuntu, to also get `LPanel-arm64`.

The build argument sets the panel version. Increment `Version` in [`internal/gate/version.go`](internal/gate/version.go) only when a change requires replacing the running gate. Keep the gate versions assigned to legacy builds fixed.

The build scripts do not run tests. To test:

```sh
npm ci --prefix web
npm test --prefix web
go test ./...
```

## Test results

On 2026-12-21, Windows x64 and WSL2 Ubuntu 24.04 x64 were used to verify TAR.GZ/TGZ uploads, release preflight checks and console log rotation. Ubuntu tests also covered switching and rolling back under an unprivileged account, keeping the old process on a failed permission check and adopting the original PID after a panel restart. Linux ARM64 was cross-compiled only.

On 2026-12-18, Windows x64 and WSL2 Ubuntu 24.04 x64 were used to verify website releases, refusal to switch on a 503 home page, downloads kept alive during rollback, version protection and platform checks. Windows also passed the Go race detector. Linux ARM64 was only cross-compiled.

Measured on 2026-12-17; real speed and interruption times depend on the environment.

| Scenario | Result |
|---|---|
| Automated tests (Windows with race detector; Ubuntu 24.04) | All passed |
| Real HTTP/WebSocket application switched 20 times under load | 313,000 requests, 0 failed, slowest 70 ms, about 3.5 s per switch |
| New version pointed at a different database | New version refused to start, old one kept serving, 0 failed |
| Panel killed in the middle of an update | Rolled back after restart, 150,000 requests, 0 failed |
| Panel upgraded under load (stop, replace, start) | 0 failed, application not restarted |
| Gate killed under load | Restarted at once, about 0.14 s of interruption |
| Ubuntu systemd stop, start, uninstall | Projects kept running and were taken over after restart |
| Panel killed and restarted with the log page open | Log view resumed with no duplicated or missing lines |
| Demo switched 19 times under constant requests | 22,000 requests, 0 failed; handles and memory of panel and gate stayed flat |

### Before production

Some things cannot be tested on a development machine. Try each once on the real server:

1. **Windows service** (administrator prompt): `service install` → `service start` → `service stop` → `service start`. Check that a project with stop method `signal` exits gracefully when restarted from the panel (services run in Session 0 without a desktop), and that projects and `LPanelGate` keep running while the panel service is stopped and are taken over when it starts.
2. **Your WebSocket clients** reconnect after a zero-downtime update and recover their state.
3. **24 hours or more of running:** add the Handles column under Task Manager → Details and check the memory and handles of `LPanel.exe` and `LPanel-gate.exe` every few hours. They should stay roughly flat, especially after releases and log rotation.

## License

[MIT](LICENSE). Third-party code and its licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
