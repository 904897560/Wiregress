# Wiregress

English | [简体中文](README-CN.md)

<img src="assets/icon/icon-connected-256.png" width="96" alt="Wiregress icon">

A Windows tray app. It connects to a relay server over **user-space** WireGuard (wireguard-go + netstack) and listens for SOCKS5 and HTTP proxy connections on the **tunnel IP**. Other clients in the VPN use these two proxies to reach targets through this Windows machine's local network.

- No wintun driver, no administrator rights, no changes to system routes or network adapters
- No CGO, so it can be cross-compiled on macOS/Linux
- Proxy authentication is optional and off by default (leave username and password empty). To turn it on, fill in both username and password on the config page

```mermaid
sequenceDiagram
    participant C as VPN client<br/>(remote engineer)
    participant R as Relay server<br/>(public IP, WireGuard)
    participant W as Windows: Wiregress<br/>(on-site laptop)
    participant T as Target<br/>(on-site network)

    Note over C,W: 1. Both sides dial out to the relay. No inbound port is needed on site.
    W->>R: WireGuard handshake (outbound UDP)
    C->>R: WireGuard handshake (outbound UDP)

    Note over C,T: 2. The client uses the proxy on the Wiregress tunnel IP.
    C->>R: TCP to tunnel IP:1080 (SOCKS5) / :8080 (HTTP)
    R->>W: forwarded inside the tunnel
    W->>T: Wiregress dials the target from the Windows local network
    T-->>C: response returns along the same path
```

Both the VPN client and Wiregress connect **out** to the relay server, so the site needs no public IP or port forwarding. The client then sends its traffic through the tunnel to the SOCKS5/HTTP proxy that Wiregress runs on its tunnel IP. Wiregress opens the real connection from the Windows machine, so the target sees the laptop's local address and needs no route back to the VPN.

## Download

Download `wiregress-<version>-windows-amd64.zip` (Windows) or `wiregress-<version>-linux-amd64.tar.gz` (Linux x86_64 CLI + `docker-compose.yml`) from [Releases](https://github.com/904897560/Wiregress/releases). For Windows, unzip and run `wiregress.exe` — no installation or administrator rights needed. For Linux Docker deployments, pull `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:0.5.2` (or `:latest`) and use [docker-compose.yml](docker-compose.yml). The current version is 0.5.2. The tray, autostart and other Windows features have not been tested thoroughly on real Windows machines yet. Issues are welcome.

## Typical scenario: a second-line engineer accessing an on-site management network remotely

On delivery and operations jobs you often see this setup: the first-line engineer's Windows laptop reaches the internet over Wi-Fi, and its wired NIC is plugged into the management network being delivered (switches, firewalls and server IPMI all sit on this network). The second-line engineer is remote and needs to reach that management network.

```
Second-line engineer (macOS/Linux/Windows)
        │ WireGuard
        ▼
   Relay server (public)
        ▲ WireGuard (initiated outbound from the site)
        │
First-line Windows laptop ──Wi-Fi──> Internet
   running Wiregress
        │ wired NIC
        ▼
   On-site management network: switches / firewalls / IPMI
```

The first-line engineer opens Wiregress and clicks Connect (连接). The second-line engineer can then use a `socks5h://` or HTTP proxy to reach the management network, with this laptop as the exit.

### Why not a remote desktop tool like ToDesk

- **Keyboard mismatch**: when the second line uses macOS and the site uses Windows, key mappings differ and it is awkward to use.
- **Only one person at a time**: only one person can control the computer at a time, so several people fight over the mouse.
- **Demanding on the network**: the remote screen needs stable bandwidth. On-site networks are usually mediocre, so it lags, and it is less efficient than using a CLI on your own computer.
- **Dragged down by the on-site computer**: if the on-site laptop is low-spec, remote desktop gets even slower.

With Wiregress, the second-line engineer works on their own computer with their own terminal, SSH client and browser. Several people can work at the same time without interfering with each other. The on-site computer only forwards TCP traffic, so its load is low.

### Why "reverse tunnel + forward proxy"

- **Reverse tunnel**: most on-site networks have no fixed public IP. Even if they do, the on-site network engineer has to set up port mapping, which often needs an approval process. Wiregress connects out from the site to the relay server, so the site does not need to open any inbound port.
- **Forward proxy**: even when the tunnel is up, devices in the management network have no route back to the VPN subnet, and nobody will change the site's routes for a single delivery. Wiregress acts as a forward proxy on the on-site computer. The devices see the request coming from this laptop's address in the management network, so no route changes are needed.
- **Web management pages work too**: devices that need a browser login, such as firewalls and server IPMI, open directly once a proxy is set in the browser or the system.

### Other features

- **Standard WireGuard protocol**: connects directly to an existing WireGuard server. No dedicated server needs to be deployed.
- **Free and lightweight**: this was the reason for building the tool. It maps the network the first-line computer sits on straight to the second-line team, which makes delivery and operations more efficient.

- **Console over Telnet**: the on-site engineer plugs a console cable (USB-to-serial) into this computer and opens Wiregress. The program maps the serial port to a Telnet port inside the tunnel, so the second-line engineer can log in to the switch's console remotely with plain `telnet`, SecureCRT or PuTTY. This suits devices that have no management IP yet, or cases where the management network itself is broken. See [Console over Telnet](#console-over-telnet).

### Before you use it

Opening the network of the on-site computer to a remote party requires the consent of the on-site network owner. In the config page's access control rules, allow only the management subnets involved in this delivery, or turn on proxy authentication. Disconnect or quit the program when the delivery is done.

## Build

Requires Go (this project is built with Go 1.27).

```sh
# Windows tray app (hidden console)
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/wiregress.exe ./cmd/wiregress

# No-GUI version (for testing on macOS / Linux)
CGO_ENABLED=0 go build -o dist/wiregress-cli ./cmd/wiregress-cli

# Linux x86_64 static binary and Docker image
make linux
make docker

# Checks and tests
go vet ./...
go test ./...
```

### Docker (Linux x86_64)

A public `linux/amd64` container image is published at `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:0.5.2` (also tagged `:latest`). Place your `wiregress.conf` next to [docker-compose.yml](docker-compose.yml) and start it with:

```sh
docker compose up -d
```

The compose file uses `network_mode: host` so outbound proxy traffic follows the host routes and optional FTP/HTTP file servers can bind directly to host NIC addresses. On Linux, `config.json` stores secrets with the `plain:` (base64, not encrypted) prefix, and Telnet Shell is unavailable (Windows ConPTY only).

### GitHub Actions CI & Release

- [`.github/workflows/ci.yml`](.github/workflows/ci.yml): runs on pushes and pull requests to `main` — checks `gofmt`, runs `make test` (vet for host/Windows/Linux + unit/integration tests), `-race` tests, inline JS syntax check, and cross-compiles both Windows and Linux binaries.
- [`.github/workflows/release.yml`](.github/workflows/release.yml): triggers on `v*` tags. It verifies that the tag matches `VERSION`, runs tests, builds `wiregress-<version>-windows-amd64.zip`, `wiregress-<version>-linux-amd64.tar.gz`, `docker-compose.yml`, and `SHA256SUMS`, and publishes the GitHub Release (tags containing `-` are marked pre-release).
- Optional Huawei Cloud SWR push: configure repository secrets `SWR_USERNAME` and `SWR_PASSWORD` (and optional variables `SWR_REGISTRY`, `SWR_IMAGE`) to also build and push the `linux/amd64` Docker image automatically on release. If unset, the Docker push step is skipped.

## Usage

1. Put `wiregress.exe` in a fixed location (autostart records the current exe path) and double-click to run it. Only one instance is allowed at a time.
2. On first run there is no config, so the config page opens automatically in the default browser. Afterwards, click Open config (打开配置) in the tray menu. The config page listens only on a random port on `127.0.0.1`, the URL carries a random token, and it is usable only from a browser on this machine.
3. On the config page, paste a wg-quick config (or choose a `.conf` file) and save. Proxy authentication is off by default, which means any host in the VPN can use the proxy (the config page shows a prominent warning). To turn authentication on, fill in both username and password. Filling in only one fails to save.
4. Click Connect (连接) on the config page, or in the tray menu. Tray icon: a cyan arrow means the tunnel has completed a handshake, a gray arrow means not connected or no handshake yet.
5. The tray menu also has: status and last handshake time, Start at login (开机自启) (writes to `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, no administrator rights needed), and Quit (退出).

### Supported wg-quick fields

- `[Interface]`: `PrivateKey`, `Address` (may appear multiple times, IPv6 included), `DNS`, `MTU` (default 1420), `ListenPort`
- `[Peer]`: `PublicKey`, `PresharedKey`, `Endpoint` (a domain name is resolved by Windows before connecting), `AllowedIPs`, `PersistentKeepalive`
- Script-type wg-quick fields such as `PostUp` and `Table` are ignored (the user-space implementation does not need them).

### Config page

| Section | Content |
| --- | --- |
| Status (运行状态) | Connection state, last handshake, bytes sent/received, current connection count, listen addresses |
| WireGuard config (WireGuard 配置) | Paste text or choose a file. A saved PrivateKey/PresharedKey is shown as `<unchanged>`; saving it as is keeps the old value |
| Proxy (代理) | SOCKS5 port (default 1080), HTTP port (default 8080), username, password (leave both empty for no authentication) |
| Console mappings (Console 映射) | One row per mapped COM port: enable switch, COM port, TCP port, baud rate, data bits, parity, stop bits. See [Console over Telnet](#console-over-telnet) |
| Remote administration (远程管理) | Switch, port, remote address (from the status), and whether the WireGuard config has a PresharedKey. See [Remote administration](#remote-administration) |
| ACL (出站访问控制（ACL）) | Two CIDR lists: Allow (允许) and Deny (拒绝) |
| Recent logs (最近日志) | The last 200 lines |

When you save while running, only a change to the WireGuard config reconnects. Everything else takes effect without reconnecting: changing the proxy ports, the ACL or the proxy authentication affects only new connections, and established connections stay up (after a port change the old port stops accepting new connections). Changing one Console mapping disconnects only that mapping's sessions. Changing the remote admin port or switch rebuilds only the remote admin listener. If a new port cannot be opened, the old settings stay in effect and the error is shown. Known limitation: one save cannot move a port onto an old port that the same save is releasing (for example swapping the SOCKS and HTTP ports); save in two steps.

### Outbound access control (ACL)

Evaluation order: **deny list > allow list > default rules**.

- The default rules deny: loopback (`127.0.0.0/8`, `::1`), the unspecified address, link-local (`169.254.0.0/16`, `fe80::/10`), multicast, and addresses on the Windows machine's own network adapters.
- The Allow (允许) list is for permitting addresses that are denied by default, such as `127.0.0.1`. It is not an allowlist: public addresses that are not in the list are still allowed as usual.
- To restrict access to certain subnets only, put all the other subnets in the Deny (拒绝) list (such as `10.0.0.0/8` and `192.168.0.0/16`).
- Domain names are resolved by the local Windows machine. **Every resolved result** must pass the ACL, and the program then dials the IP that passed the check directly, so a second resolution cannot bypass it. IPv4-mapped addresses such as `::ffff:127.0.0.1` are converted back to IPv4 before the check.

## Console over Telnet

Wiregress can map a COM port of the Windows machine to a TCP port on the tunnel IP. The protocol is basic Telnet negotiation, so a remote engineer can log in to the console of an on-site device with an ordinary `telnet`, SecureCRT or PuTTY.

### Configuration

In the Console mappings (Console 映射) section of the config page, click Add mapping (添加映射) and fill in:

| Field | Description |
| --- | --- |
| Enable (启用) | Only enabled mappings listen. Disabled rows are kept but still validated |
| COM port (COM 口) | Choose from the list of COM ports on this machine (USB devices show their friendly name), or type a port that is not listed. The Refresh (刷新) button lists the ports again |
| TCP port (TCP 端口) | The port to listen on, on the tunnel IP. A new row takes the smallest unused port from 2001. It must differ from the SOCKS5 and HTTP ports and from other mappings |
| Baud rate (波特率) | Default 9600. Any positive integer up to 4000000; common values are in the drop-down |
| Data bits (数据位) | 5-8, default 8 |
| Parity (校验) | none / odd / even / mark / space, default none |
| Stop bits (停止位) | 1 / 1.5 / 2, default 1 |

The same COM port (case-insensitive) cannot appear twice. Saving while connected disconnects only the sessions of mappings that changed (clients see "映射配置已修改，连接已断开", meaning the mapping was changed and the connection closed); unchanged mappings keep their sessions. The status area shows, for each mapping, the listen address, whether the COM port is open, the number of clients online, bytes in each direction and the last error.

### Usage

The COM port is opened when the first client connects and closed when the last one disconnects.

```sh
# Wiregress on Windows is 10.8.0.4, and COM3 is mapped to TCP port 2001
telnet 10.8.0.4 2001
```

On connecting, the server sends the Telnet negotiation, replays the most recent 4 KiB of serial output, then prints a line such as `Wiregress: COM3 9600 8N1，当前 2 人在线` (the Chinese part means "2 people online now").

- **Several people share one session.** Output from the serial port goes to every connection, and the input of every connection goes to the serial port, so input from different people interleaves.
- **Sending a break**: in `telnet`, press `Ctrl+]` to get the `telnet>` prompt and enter `send brk`. Wiregress then sends a 250 ms break on the serial port.
- A connection that cannot keep up is disconnected, which does not affect the others. If the serial port fails (for example a USB adapter is unplugged), all connections are told and disconnected, and the next connection tries to open the port again. If the port cannot be opened, the client gets the error and is disconnected.
- **Console ports have no authentication** and are not subject to the outbound ACL. Any host in the VPN can connect. Limit access with the relay server's firewall.

## Zero-config distribution

Put `wiregress.exe` and your WireGuard config in the same folder (or the same zip), send it to the person on site, and they just double-click `wiregress.exe`. No pasting, no clicking Connect.

- Lookup order: first a file named `wiregress.conf` in the exe's folder (case-insensitive). If it does not exist, all `*.conf` files in that folder (case-insensitive, not recursive) are sorted by file name and the first one that parses as a valid wg-quick config is used. If `wiregress.conf` exists but is invalid, that is an error; Wiregress does not fall back to the other `.conf` files. A UTF-8 BOM and CRLF line endings are fine.
- The SHA-256 of the file is stored in `config.json` (`sidecar_hash`). The file is imported only when its hash differs from the stored one. If the file has not changed, changes made on the local config page are **not** overwritten at the next start. To push a new config, replace the file.
- When a valid file is found, Wiregress connects automatically on **every** start, ignoring the "auto connect" switch (启动程序后自动连接), and does not open the browser on first run. The file is never modified or deleted.
- If every candidate is invalid, Wiregress logs the error, shows it in the tray menu and tooltip (the tray library has no balloon notifications) and in the Status area of the config page (`sidecar_error` in `api/status`), then starts as usual. `api/status` also has `sidecar_file`, the name of the file in use (file name only, no directory).
- `wiregress-cli` does the same when `-config` is not given.

## Remote administration

Once connected, Wiregress also serves the same config page on the tunnel IP, so a second-line engineer can look at and change the settings without anyone on site clicking anything.

- Address: `http://<tunnel IP>:9090/`, for example `http://10.8.0.4:9090/`. The addresses are shown in the tray menu and in the Remote administration (远程管理) section of the local config page. The port is `remote_admin_port` (default 9090). It is on by default (`remote_admin`); switch it off in the same section. It listens on the tunnel IP only and the outbound ACL does not apply to it.
- Login: the **PresharedKey** of any `[Peer]` in the WireGuard config Wiregress is using. Paste it into the login page (the key is whitespace-trimmed and compared in constant time against every PSK). **Without a PresharedKey nobody can log in**; the page then says "当前 WireGuard 配置没有 PresharedKey，无法远程登录" (the current WireGuard config has no PresharedKey, so remote login is impossible). On the relay server, give the Wiregress peer a PresharedKey (`wg genpsk`, then `PresharedKey = ...` in both the server's `[Peer]` and the Wiregress config).
- A logged-in user has full permissions: everything the local config page can do, including changing the WireGuard config and disconnecting. Secrets are never echoed: keys and the proxy password show as `<unchanged>`.
- Session: a random cookie (`HttpOnly; SameSite=Strict`), valid for 12 hours of inactivity. Saving a config that changes the set of PresharedKeys signs everyone out. There is a Log out (退出登录) button.
- Rate limit: 5 failed logins from one remote IP within 1 minute lock that IP out for 5 minutes (HTTP 429, even with the right key). Login, failure, lockout, logout and every state-changing request are logged with the remote address, never with the key or request body.
- Request checks: `Host` must equal the address the request arrived on, and `POST` needs `Content-Type: application/json` and a same-origin `Origin`.
- Disconnecting, or saving a changed WireGuard config, can cut your own access, and only someone on site can bring it back. The page shows a permanent warning and asks for confirmation. Only a WireGuard config change reconnects and shows the reconnect confirmation. After a save that reconnects, the page shows "正在重连…" (reconnecting) and polls every 2 seconds for up to 60 seconds. Changing the proxy, ACL or authentication does not reconnect and does not affect established connections.
- Changing the remote admin port or turning remote admin off asks for confirmation first ("the current remote page will become unreachable"; after turning it off, only someone on site can restore it). After a successful port change the page shows a link to the new address.

## Local network interface information

The config page (local and remote) has a card named "本机网卡" (Local network interfaces) that lists the NICs of the Windows machine, so a remote engineer can check the on-site network. It is collapsed by default and loads only when you click the title; it has a "刷新" (Refresh) button. Each interface gets one row: a status dot (green for up, grey otherwise), the name (the description as secondary text), addresses (CIDR), gateways, DNS servers, DHCP yes/no, MAC, link speed (Mbps/Gbps) and MTU. Loopback and virtual interfaces (tunnels, Hyper-V, VMware, TAP/Wintun and so on) are hidden unless you tick "显示环回和虚拟接口" (Show loopback and virtual interfaces).

- API: `GET api/interfaces` returns `{"interfaces":[...]}`. If reading fails it still returns 200 with an `error` field. The remote page needs a login first (401 otherwise).
- On Windows everything comes from `GetAdaptersAddresses`. On macOS and Linux (`wiregress-cli`) only the basic fields are filled in; gateways, DNS and DHCP are empty.
- The same data feeds the listen address picker of the FTP server: it lists each interface's IPv4 and IPv6 addresses, grouped by interface.

## FTP server

Wiregress has a built-in anonymous FTP server (written from scratch, no third-party library) for moving files through the tunnel: the second-line engineer puts firmware in a folder on the on-site Windows machine and the switch, router or AP pulls it with its own FTP client. Or the other way round: a device pushes its config or logs to this machine and the remote side picks them up.

- Turn it on in the "文件服务（FTP / HTTP）" (file service) section of the config page. It is off by default (`ftp.enabled`). Settings live in the `ftp` section of `config.json`: `enabled`, `port` (default 21), `listen`, `root`, `read_only`, `passive_ports`.
- **Listen addresses** (`listen`, default `["tunnel"]`): `tunnel` means every tunnel IP. You can also give local IPv4/IPv6 addresses, or `0.0.0.0` / `::`. The page shows check boxes for the tunnel IP and for each interface's addresses (from the interface card). Listening on a local address (reachable from the LAN) may make the Windows firewall pop up a prompt.
- **Root directory** (`root`): empty means the folder the exe is in. Everything is confined to the root: `../`, absolute paths and symbolic links cannot escape it (implemented with `os.OpenRoot`).
- **`.conf` files are hidden**: in the exe's folder, files whose names end in `.conf` (case-insensitive) do not appear in `LIST`/`NLST`/`MLSD`, and downloading, uploading, deleting, renaming, `SIZE`, `MDTM` and `MLST` on them all return 550. The `wiregress.conf` used for zero-config distribution contains a private key and cannot be fetched over FTP. `.conf` files in subfolders are not affected. If you point the root somewhere else, only the exe's folder is hidden.
- **Read-only** (`read_only`): `STOR`, `APPE`, `DELE`, `MKD`, `RMD`, `RNFR` and `RNTO` return 550.
- **Passive ports** (`passive_ports`, for example `50000-50100`): passive data connections pick a random free port in this range. The range can hold at most 1001 ports and must not contain the FTP port. Leave it empty to let the system choose. Data connections use the same network as the control connection, so with a tunnel listener the data connection is inside the tunnel too.
- Protocol: `USER` (`anonymous` or `ftp`; any other user gets 530), `PASS` (anything), `PWD`, `CWD`, `CDUP`, `TYPE`, `PASV`, `EPSV`, `PORT`, `EPRT`, `LIST`, `NLST`, `MLSD`, `MLST`, `RETR`, `STOR`, `APPE`, `REST` (resume works for both downloads and uploads), `SIZE`, `MDTM`, `DELE`, `MKD`, `RMD`, `RNFR`/`RNTO`, `ABOR`, `FEAT`, `OPTS UTF8 ON` and so on. File names are always UTF-8. `LIST` uses the Unix `ls -l` style, which the Windows client and most device clients understand. `TYPE A` does no newline conversion.
- Limits: at most 20 simultaneous connections (the next gets 421); a control connection idle for 5 minutes is closed (time spent in a transfer does not count); the server waits 30 seconds for a data connection; the target of `PORT`/`EPRT` must be the control connection's peer address and the port must be at least 1024. Logins, downloads, uploads (with byte counts), deletes, renames and directory creation/removal are logged with the remote address and the path.
- The Status area of the config page shows the FTP listen addresses, the connection count and the last error (`ftp_listen`, `ftp_conns`, `ftp_error` in `api/status`).
- Hot apply on save: changing only the root, read-only or passive ports updates the server in place (new sessions use the new values, no listener is reopened). Changing the port or listen addresses opens only the new listeners and closes the ones no longer needed after that succeeds. The tunnel is not reconnected (`reconnected=false`).
- FTP is not subject to the outbound ACL and has no authentication. **FTP is only available while the service is running (connected)**: it stops when Wiregress disconnects, including the listeners on local addresses.

Examples:

```bash
# A switch pulls firmware from the Wiregress machine (tunnel IP 10.8.0.4, firmware in the exe's folder)
switch# copy ftp://10.8.0.4/firmware.bin flash:

# From the remote side with a command-line client: user anonymous, any password
ftp 10.8.0.4
ftp> binary
ftp> get firmware.bin
ftp> put switch-backup.cfg
```

Things to know:

- **It is anonymous and read-write by default.** Any host that can reach a listen address can download, upload and delete files. If you only need downloads, tick read-only ("只读"). Listening on `0.0.0.0` or a local interface address exposes the folder to the whole LAN.
- **Plain FTP.** The user name, data and file names are not encrypted. Inside the tunnel WireGuard protects them; on a local interface address nothing does.
- **Windows firewall**: the first listener on a local interface address may trigger the Windows firewall prompt. Listening on the tunnel IP only normally does not.
- **Passive ports**: if a relay server's firewall sits between the client and Wiregress (for example the client is on the other side of the relay and reaches Wiregress through forwarding), open the FTP control port and the passive port range there. This is why you should set `passive_ports` explicitly instead of relying on random system ports.
- Hiding only applies to the exe's folder: a `.conf` in some other folder that you use as the root is visible.

## HTTP file service

Many devices can fetch files over HTTP but not FTP, and `curl` or a browser is easier than an FTP client. Wiregress can serve the same root folder over HTTP (written from scratch on top of `net/http`). It is off by default.

- Turn it on in the "文件服务（FTP / HTTP）" (file service) section of the config page. Settings live in the `http_files` section of `config.json`: `enabled` (default false) and `port` (default 8000). The **root directory, listen addresses and read-only flag are the ones of the `ftp` section** (`root`, `listen`, `read_only`), so FTP and HTTP always show the same folder. Passive ports apply to FTP only.
- Download: `GET`/`HEAD` on a file, with `Range` and `If-Modified-Since`. `GET` on a folder returns a plain HTML list (name, size, modification time; no JavaScript) with an upload form at the bottom (hidden in read-only mode). A folder URL without a trailing `/` is redirected (301).
- Upload: `PUT /path/file` creates the file (201) or overwrites it (204); the parent folder must exist (otherwise 409). `POST` to a folder with a `multipart/form-data` form, field `file` (several allowed), uploads into that folder and redirects back (303). Only the base name of an uploaded file name is used; empty names, `.`, `..` and names with `\` are rejected. Uploads go to a temporary file in the target folder (`.wiregress-upload-*`, not listed) and are renamed over the target when complete, so an interrupted upload leaves nothing behind and never damages an existing file.
- Read-only mode: `PUT` and `POST` return 403. Other methods return 405.
- Confinement: every file access goes through `os.OpenRoot`; `../`, `%2e%2e/` and symbolic links cannot escape the root. `.conf` files in the exe's folder (case-insensitive, including links to them) are hidden from lists, return 404 and cannot be uploaded to (403), exactly like FTP.
- Log lines have the remote address, method, path, status code and byte count.
- Like FTP: **anonymous, plain text, no ACL, read-write by default**, and only available while the service is running. Listening on a local address may trigger the Windows firewall prompt. A hot apply on save opens the new listeners first and closes the old ones after that succeeds; the tunnel is not reconnected.
- Ports on the tunnel IP must not clash with the SOCKS5, HTTP proxy, Console, remote administration or FTP ports (including the FTP passive range); the config check says which one.

```bash
# A switch pulls firmware (tunnel IP 10.8.0.4, firmware in the exe's folder)
switch# copy http://10.8.0.4:8000/firmware.bin flash:

# From the remote side
curl -T switch-backup.cfg http://10.8.0.4:8000/
curl -O http://10.8.0.4:8000/firmware.bin
# or open http://10.8.0.4:8000/ in a browser and use the upload form
```

## Telnet Shell

Sometimes the second-line engineer needs a command line on the on-site Windows machine (check the routing table, ping a device, restart a service). The Telnet Shell gives a PowerShell or cmd session over Telnet, inside the tunnel. It is off by default and **Windows only**.

- Turn it on in the "Telnet Shell" section of the config page. Settings live in the `shell` section of `config.json`: `enabled` (default false), `port` (default 2323), `program` (`powershell` or `cmd`), `max_sessions` (1–50, default 5) and `idle_timeout_min` (1–1440, default 30).
- Connect: `telnet <tunnel IP> 2323`, for example `telnet 10.8.0.4 2323`. Use a client that supports **NAWS (window size) and UTF-8**, such as PuTTY or SecureCRT in Telnet mode; the window size is applied to the console and changes follow window resizing.
- Login: Wiregress asks `PresharedKey: ` (no echo, backspace works). Paste the **PresharedKey** of any `[Peer]` of the WireGuard config in use, the same key that logs in to remote administration. 3 wrong tries disconnect. Without a PresharedKey nobody can log in ("当前配置没有 PresharedKey，无法登录").
- Rate limit: it is the **same limiter as remote administration**: 5 failed logins from one remote IP within 1 minute lock that IP out for 5 minutes, and a lockout caused on one side also applies to the other.
- It listens on the tunnel IPs only, never on local addresses, and the outbound ACL does not apply.
- The shell is a real console (ConPTY) started in the exe's folder, with the process tree in a Job Object that is killed when the session ends. PowerShell and cmd are started with UTF-8 output. After `max_sessions` connections (including ones still logging in) new connections are refused. A session with no input from the client for `idle_timeout_min` minutes is disconnected (shell output does not count as activity). When the shell exits, or the connection drops, the other side is closed too.
- Hot apply: any change to the Shell settings disconnects the existing sessions with "Shell 配置已修改，连接已断开" and applies the new settings; the tunnel is not reconnected. Logs have login success, failure and lockout and the session start and end with the remote address and duration, never what was typed or printed and never the key.

**Risk: anyone who passes the login runs arbitrary commands as the Windows user that runs Wiregress.** Whoever holds the conf file knows the PresharedKey. The session is plain Telnet inside the WireGuard tunnel. Keep it off unless you need it, and limit who can reach the port with the relay server's firewall.

```bash
telnet 10.8.0.4 2323
PresharedKey: <paste the PresharedKey>
PS C:\wiregress> ipconfig /all
```

## Relay server configuration example

Assume the relay server's `wg0` address is `10.8.0.1/24`, Wiregress on Windows is `10.8.0.2`, and there is another client at `10.8.0.3`.

`/etc/wireguard/wg0.conf` (relay server):

```ini
[Interface]
Address = 10.8.0.1/24
ListenPort = 51820
PrivateKey = <server private key>

# Wiregress on Windows
[Peer]
PublicKey = <Wiregress public key>
AllowedIPs = 10.8.0.2/32

# Regular client
[Peer]
PublicKey = <client public key>
AllowedIPs = 10.8.0.3/32
```

The config imported into Wiregress on Windows:

```ini
[Interface]
PrivateKey = <Wiregress private key>
Address = 10.8.0.2/32
# MTU = 1420

[Peer]
PublicKey = <server public key>
Endpoint = vpn.example.com:51820
AllowedIPs = 10.8.0.0/24      # Only needs to send replies back to the VPN subnet
PersistentKeepalive = 25      # Windows is behind NAT; this is required, otherwise the server cannot reach in
```

### Allowing and forwarding

Wiregress's proxies listen on the tunnel IP, so traffic from a client to `10.8.0.2` is peer-to-peer forwarding inside wg0. The server must enable forwarding and allow it:

```sh
sysctl -w net.ipv4.ip_forward=1        # To make it persistent, write it under /etc/sysctl.d/

# Docker host as an example: Docker changes the default FORWARD policy to DROP,
# so custom rules go in the DOCKER-USER chain (it runs before Docker's own rules and is not wiped on restart)
iptables -I DOCKER-USER -i wg0 -o wg0 -j ACCEPT
# Allow only client -> Wiregress proxy ports (stricter, recommended):
iptables -I DOCKER-USER -i wg0 -o wg0 -s 10.8.0.3 -d 10.8.0.2 -p tcp -m multiport --dports 1080,8080 -j ACCEPT
iptables -I DOCKER-USER -i wg0 -o wg0 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
```

On a host without Docker, replace `DOCKER-USER` with `FORWARD`.

**MASQUERADE is optional.** Wiregress's proxies use the tunnel IP, replies go out wg0 by destination address `10.8.0.x`, and the client and Wiregress are in the same wg0 subnet, so no NAT is needed. You need it only if you also want VPN clients to reach the internet through the server:

```sh
iptables -t nat -A POSTROUTING -s 10.8.0.0/24 -o eth0 -j MASQUERADE
```

If the client's `AllowedIPs` is only `10.8.0.0/24`, the client sends only VPN-subnet traffic into the tunnel, and the proxy address `10.8.0.2` is inside it.

## Client usage examples

```sh
# Domain names are resolved on the Windows side, so be sure to use socks5h (h = the proxy resolves domain names)
curl -x socks5h://10.8.0.2:1080 https://example.com/

# HTTP proxy
curl -x http://10.8.0.2:8080 https://example.com/

# Environment variables
export ALL_PROXY=socks5h://10.8.0.2:1080
export https_proxy=http://10.8.0.2:8080

# git, ssh (ProxyCommand)
git config --global http.proxy socks5h://10.8.0.2:1080
ssh -o ProxyCommand='nc -X 5 -x 10.8.0.2:1080 %h %p' host

# With authentication on, put username:password@ before the address, for example
curl -x socks5h://username:password@10.8.0.2:1080 https://example.com/
# If nc does not support SOCKS5 authentication, use ncat --proxy-auth instead
```

With authentication on, if the password contains characters such as `@ : / %`, percent-encode them in the URL.

Note: only `CONNECT` is supported, **not UDP ASSOCIATE**, so DNS-over-UDP and QUIC/HTTP3 cannot be forwarded through SOCKS5.

## Data locations

| File | Description |
| --- | --- |
| `%APPDATA%\Wiregress\config.json` | Config. The full WireGuard config (including the private key and PresharedKey) and the proxy password are encrypted with Windows DPAPI (`CryptProtectData`, current user) before being written |
| `%APPDATA%\Wiregress\wiregress.log` | Log. Rotated at 1 MiB per file, with 3 old files kept |

On non-Windows platforms (for development testing only), values use a `plain:` prefix and are only base64, **not encrypted**. DPAPI ciphertext can only be decrypted by the same Windows user, so after changing machine or user you must import the config again.

The log redacts the proxy password and 32-byte keys in base64 and hex form.

## Command-line version

```sh
./wiregress-cli -import wg0.conf              # First time: import the config and start
./wiregress-cli                               # Afterwards, reads the saved config directly
./wiregress-cli -web                          # Also starts the config page and prints its URL
./wiregress-cli -config ./my.json -show-password -log ./wiregress.log
```

Default config paths: macOS `~/Library/Application Support/Wiregress/config.json`, Linux `~/.config/Wiregress/config.json`.

## Directory layout

```
cmd/wiregress       Tray app entry point
cmd/wiregress-cli   No-GUI version
internal/wgconf     wg-quick parsing, IpcSet generation, key redaction/restoration
internal/tunnel     wireguard-go + netstack lifecycle and state
internal/proxy      Shared helpers; the two proxies in socks5/ and httpproxy/
internal/acl        Outbound ACL and a Dialer that applies the checks
internal/console    COM port to Telnet mapping (Telnet negotiation, shared sessions, serial port listing)
internal/ftpd       anonymous FTP server (confined to the root with os.Root, .conf hiding)
internal/httpfiles  anonymous HTTP file service (same root and hiding as FTP; uploads via temporary file + rename)
internal/shell      Telnet Shell (PresharedKey login, ConPTY on Windows)
internal/auth       PresharedKey check and login rate limiter shared by remote administration and the Telnet Shell
internal/netinfo    local network interface information (GetAdaptersAddresses on Windows)
internal/service    Combines the tunnel with the proxies and console mappings; includes end-to-end integration tests
internal/config     config.json read/write (encrypted)
internal/logx       Rotation, redaction, in-memory ring buffer
internal/platform   DPAPI, autostart, single instance, open browser (split by platform with build tags)
internal/ui         Config page (HTTP) and tray (Windows only)
```

## Security notes

- **No authentication by default, open to every host in the VPN.** Use it together with access control rules (the ACL and the relay server's firewall), or turn on authentication.
- **The Console ports have no authentication either.** Anyone in the VPN who can reach a mapped TCP port can type into the device's console, and the ACL does not apply to them. Map only the COM ports you need and limit access with the relay server's firewall.
- **Expose the proxy only to clients in the VPN that you trust.** Anyone who can connect to the proxy (or anyone holding the password when authentication is on) can reach the internal network with this Windows machine's network identity (`10.x`, `192.168.x` and so on are allowed by default). If the network this machine sits on has sensitive services, add those subnets to the ACL Deny (拒绝) list.
- On the relay server, use the firewall to limit which clients can reach `Wiregress` on `1080/8080` (see the `iptables` examples above).
- With authentication on, it uses plaintext Basic / RFC1929 username and password. They travel inside the WireGuard tunnel, so the link itself is encrypted. Do not map these two ports to the public internet.
- The program does not generate passwords automatically. When you turn on authentication, set a sufficiently long random password yourself. The program does not rate-limit failed proxy logins (remote administration does, see above).
- Loopback, local addresses and link-local are denied by default to stop clients from using the proxy to reach local services on this Windows machine (including the config page). Think carefully before allowing `127.0.0.0/8`.
- Protections of the config page: it listens only on `127.0.0.1`, the URL contains a 192-bit random token, `Host` is checked (against DNS rebinding), and write operations require `application/json` and check `Origin` (against CSRF). Other users on the same machine may still see the URL through the process list or browser history, so be careful on multi-user machines.
- The private key is bound to the current Windows user through DPAPI, but a malicious program running as the same user can decrypt it as well.
- **A `wiregress.conf` file contains the private key in plain text.** Send it only to people you trust, and delete the copies when the job is done.
- **FTP is anonymous and plain text, and read-write by default.** Any host that can reach a listen address can upload to and delete from the root folder, and the ACL does not apply. Tick read-only ("只读") if you only need downloads, and avoid listening on `0.0.0.0` or local interface addresses unless you have to.
- **The HTTP file service is anonymous and plain text too, read-write by default**, and it shares the root, listen addresses and read-only flag with FTP. Anyone who can reach it can upload and overwrite files in the root folder.
- **Anyone who has the conf file also knows the PresharedKey, so they can log in to remote administration and to the Telnet Shell too** (when the config has a PresharedKey and the remote side can reach port 9090 / 2323 through the tunnel).
- **The Telnet Shell runs arbitrary commands as the Windows user that runs Wiregress for anyone who passes the PresharedKey login.** It is plain Telnet inside the tunnel and shares the login rate limit with remote administration. Keep it off unless needed, and use the relay server's firewall to allow only the second-line engineers' addresses to reach its port.
- Remote administration gives full control over Wiregress. On the relay server, use the firewall to allow only the second-line engineers' addresses to reach port 9090 on the Wiregress tunnel IP.
- **Remote administration is plain HTTP inside the tunnel, with no TLS.** The WireGuard tunnel encrypts it on the wire, but the relay server and anyone on the VPN who can read the traffic at the tunnel endpoints are trusted.

## Known limitations

- Only TCP `CONNECT` is supported. There is no UDP ASSOCIATE and no SOCKS5 BIND.
- The Endpoint domain name is resolved only once, at connect time. After the server IP changes, disconnect and reconnect.
- One WireGuard config, one `[Interface]`.
- The tray is available only on Windows (`wiregress.exe`); on macOS/Linux use `wiregress-cli`.
- Plain HTTP forwarding handles only `http://` absolute URIs and does not forward `Upgrade` requests such as WebSocket. Use `CONNECT` when you need that.
- Forwarded connections have no idle timeout: after one side half-closes, the other side can stay open indefinitely.
- Console over Telnet: no flow control (RTS/CTS, XON/XOFF), and no RFC 2217, so the remote side cannot change the serial parameters. Several people connected at once share one session, so their input interferes.
- The real serial port has only been tested against fake serial ports so far. It has not been verified on a real Windows machine with real hardware.
- Zero-config distribution: when `wiregress.conf` exists it is the only file used, and if it is invalid there is no fallback to other `.conf` files. A hash that has not changed never overwrites local edits.
- FTP: plain anonymous FTP only, no FTPS/SFTP, no users or permissions. `PASV` works for IPv4 control connections only (use `EPSV` on IPv6). Uploads write straight to the target file with no temporary file, so an interrupted transfer leaves a partial file. `.conf` hiding only applies to the exe's folder. When re-enabling FTP, or going back to a tunnel port that was just closed, netstack may refuse to listen because the port still has old connections; save again a little later.
- HTTP file service: plain anonymous HTTP only, no HTTPS, no authentication, no `DELETE`/`MKCOL`/WebDAV (other methods return 405). No size limit on uploads; a full disk shows up as a 500. There is no directory creation: upload into an existing folder.
- Telnet Shell: Windows only (other systems answer "仅支持 Windows" and drop the session). It needs a Telnet client that handles NAWS and UTF-8; clients without NAWS get 120x30. The login is a PresharedKey typed over plain Telnet inside the tunnel. The ConPTY, Job Object and PowerShell/cmd launch code has only been cross-compiled and vetted, not run on a real Windows machine; the session logic is tested with a fake process. Login failure counters are in memory and reset when the program restarts.
- Local interface information: on non-Windows only the basic fields exist (no gateways, DNS or DHCP). "Virtual" is a guess from the interface type and keywords in the name or description, so it can be wrong.
- Remote administration: HTTP only, no TLS. Sessions and login rate-limit counters live in memory and are cleared when the program restarts. It cannot be used when the WireGuard config has no PresharedKey.
- The tray shows a sidecar error only as a menu row and tooltip, because the tray library has no balloon notifications. The new tray rows have been cross-compiled and vetted, but not run on a real Windows machine.

## License

[Apache-2.0](LICENSE). Depends on wireguard-go (MIT), gVisor (Apache-2.0), fyne.io/systray (Apache-2.0), go.bug.st/serial (BSD-3-Clause) and golang.org/x/* (BSD-3-Clause).

WireGuard is a registered trademark of Jason A. Donenfeld. This project is not affiliated with the official WireGuard project; it is only a client that implements the compatible protocol.
