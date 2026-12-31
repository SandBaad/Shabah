<p align="center">
  <img src="./media/shabah-banner.png" alt="Shabah" width="100%">
</p>

<h1 align="center">Shabah</h1>
<p align="center"><b>A quiet, modern web panel for Xray. Free, open source, no ads.</b></p>

<p align="center">
  <a href="https://github.com/SandBaad/Shabah/releases"><img src="https://img.shields.io/github/v/release/SandBaad/Shabah.svg" alt="Release"></a>
  <a href="https://github.com/SandBaad/Shabah/releases"><img src="https://img.shields.io/github/downloads/SandBaad/Shabah/total.svg" alt="Downloads"></a>
  <a href="https://www.gnu.org/licenses/gpl-3.0.en.html"><img src="https://img.shields.io/badge/license-GPL%20V3-blue.svg" alt="License"></a>
</p>

<p align="center"><a href="#فارسی">فارسی</a> · <a href="#install--upgrade">Install</a> · <a href="#whats-new-in-shabah">What's new</a></p>

> **Disclaimer:** This project is for personal learning and communication. Please do not use it for illegal purposes.

Shabah ("ghost" in Persian) is a free Xray panel for people who run their own servers: one panel to create users, hand out subscription links and keep the servers out of sight. It is based on [alireza0/x-ui](https://github.com/alireza0/x-ui) and keeps everything it can do, with a new interface, much stronger security, and a network of servers you can manage from one place. No ads, no sponsor banners, no tracking. Linux only. English and Persian (right to left).

## What's new in Shabah

**Tunnels that change over by themselves** (1.20)
- A private route between an entry server in Iran and an exit abroad has five ways to get through: GRE, a real website's look (REALITY), QUIC with scrambled packets, mKCP that looks like an internet call, and inside ping.
- The entry checks all of them. When one is blocked, the next takes over in 3 to 4 seconds, and the former comes back once it has been fine for a while. One switch turns this off; then you pick the method yourself.
- The exit opens no new public port: it calls the entry. Keys and ports differ for every pair of servers.
- Clients behind an entry server keep their own address on the main panel: it is passed on sealed, and blocking and limits by address work for them too. (1.21)

**A backup of the main server** (1.20)
- One server abroad holds a live copy: the same configs, clients, keys, rules and subscription links, with one shared quota.
- *Always on* serves clients along with the main server. *Asleep* serves nobody until the main server dies or its address is blocked in Iran, then wakes by itself.
- Clients behind an entry server are taken to the backup without doing anything. Others need an app that chooses the best server by itself. If the main server is gone for good, the backup can go on as a full panel.
- The address of the main server got blocked? One button leads everybody to the backup, with the same subscription link. The DNS record is changed by you or through Cloudflare, and the panel checks from everywhere that it arrived, also from your servers in Iran. (1.27)
- And if you will not go back, the two change places: the backup becomes the main panel with all clients, tunnels and settings, and the former one its backup. As often as you like. (1.27)

**A network of servers**
- Add a server with a one-time code and approve it by its fingerprint. Servers report over mutual TLS.
- Routes pass clients from an entry server to an inbound abroad. The traffic stays protected end to end by Xray, and routes go on with the last plan while the main panel is away.
- A server that belongs to a main panel shows a single page: clients, this server, the tunnel with its live ping, and the main panel. An entry server runs no core for clients and holds no configs.
- One Xray version everywhere: change it on the main panel and the others follow one at a time. A server that cannot start it goes back, and the rollout stops there.
- After an update of the main panel you are asked whether the other servers get it too. They get it from the main panel, so a server in Iran does not need GitHub.

**Ads, children and lists**
- Ad blocking on the server for everybody or only for those who want it, with a switch on each client's own page. Clients install nothing. Ads inside YouTube stay.
- Hide adult content for the clients you choose; Google, Bing and DuckDuckGo then search in safe mode.
- Ready-made rules: close every connection to Iran, China or Russia, close harmful sites, prevent abuse reports.
- Every list in one place, with one button that updates all of them and a switch to do it every night. Nobody is cut off, and a damaged list is refused.

**Clients**
- One place for each person: configs, quota and end date shared by all of them, devices, addresses and usage per day. An old device can be blocked.
- Usage stays until the client is deleted, also when a config is taken away.
- See which config somebody uses right now, with live speed. Groups, sorting, and changes for many clients at once.
- A page of their own behind the subscription link: traffic, end date, QR code and apps, in English or Persian. Clash and Mihomo get a ready profile.

**Reach: filtering noticed early**
- The panel sees when connections of one network open and then freeze, when somebody in Iran knocks on a REALITY inbound without a key, and when Iran's networks vanish from the world's routes. It says why it is worried, and can tell you by Telegram or e-mail.
- A map shows the way of every network to your server, through each of your servers in Iran, and where it stops.
- It can learn what an ordinary minute on your server looks like, with small models that run on the server itself, and say when one is not. Off until you turn it on. ([how it works](./docs/reach-observer.md)) (1.28)
- Clients do nothing for it, and what it records stays on your servers for two weeks.

**Security and staying hidden**
- **Hidden by default:** a fresh install listens only on 127.0.0.1 and is opened through an SSH tunnel. `shabah access` switches to an HTTPS domain with a secret path (everything else gets a 404) or to public access.
- Sign in with fingerprint or Face ID (passkeys), two-step verification with 10 backup codes, and an IP is locked after repeated wrong passwords.
- Random panel port, panel path and subscription address for every install; wrong passwords are never logged, and yours is kept as a hash only.
- A login ends when you log out, change the password or two-step verification, or restore a backup.
- Devices and addresses of clients are kept for 90 days; visited sites are not recorded. To name the network of an address, only its first part is sent to Team Cymru (DNS).

**Look, install and run**
- Black and white, dark or light, made for a desktop and a phone, in English and Persian (right to left).
- Runs next to 3x-ui or another x-ui without touching it (own service, folders and ports).
- Updates are checked before they replace anything, and roll back by themselves if the new version doesn't start.
- A backup is tried out when you restore it. If Xray does not start with it, everything is as it was and the panel says why.
- A smart firewall (`shabah firewall`) that never resets ufw and won't block servers that run tunnels or Docker.

All changes, version by version: [CHANGELOG](./CHANGELOG.md).

<p align="center"><img src="./media/shabah-overview.jpg" alt="Overview" width="100%"></p>
<p align="center">
  <img src="./media/shabah-servers.jpg" alt="Servers, smart tunnels and a backup" width="49%">
  <img src="./media/shabah-entry-server.jpg" alt="The page of an entry server" width="49%">
</p>
<p align="center"><img src="./media/shabah-phone.jpg" alt="On a phone, dark and light, English and Persian" width="100%"></p>

## Quick Overview
| Features                               |      Enable?       |
| -------------------------------------- | :----------------: |
| Multi-Protocol                         | :heavy_check_mark: |
| English and Persian (RTL)              | :heavy_check_mark: |
| Multi-server network with routes       | :heavy_check_mark: |
| Smart tunnels (five methods)           | :heavy_check_mark: |
| Live or sleeping backup server         | :heavy_check_mark: |
| Main server and backup change places   | :heavy_check_mark: |
| Ad blocking and adult filter           | :heavy_check_mark: |
| Early warning of filtering             | :heavy_check_mark: |
| Passkeys                               | :heavy_check_mark: |
| Hidden panel (SSH tunnel / domain)     | :heavy_check_mark: |
| Multi-Client/Inbound                   | :heavy_check_mark: |
| Advanced Traffic Routing Interface     | :heavy_check_mark: |
| Client & Traffic & System Status       | :heavy_check_mark: |
| Date & Traffic Cap Based on First Use  | :heavy_check_mark: |
| REST API                               | :heavy_check_mark: |
| TG Bot (DB backup + admin + client)    | :heavy_check_mark: |
| Subscription Service (link + info)     | :heavy_check_mark: |
| Search in Deep                         | :heavy_check_mark: |
| Dark/Light Theme                       | :heavy_check_mark: |
| Two-step verification (TOTP)           | :heavy_check_mark: |
| Login brute-force protection           | :heavy_check_mark: |
| IP Limit per client (Linux Only)       | :heavy_check_mark:* |
  
## Install & Upgrade

```sh
bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)
```

### Stable and test versions

`main` holds the stable versions (`1.10.0`). `dev` holds test versions (`1.11.0-dev.1`), published as prereleases. A panel offers only stable versions unless you choose the Dev channel in its update window. To install the newest test version on a server:

```sh
bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh) dev
```

### Non-interactive Install

On a fresh install, you can skip the questions and set the login info with environment variables. Any variable you leave out gets a random value.

| Variable | Description |
| --- | --- |
| `XUI_NONINTERACTIVE` | Set to `1` to never ask questions during the install |
| `XUI_USERNAME` | Panel username |
| `XUI_PASSWORD` | Panel password |
| `XUI_PANEL_PORT` | Panel port |
| `XUI_WEB_BASE_PATH` | Panel web base path |

```sh
XUI_NONINTERACTIVE=1 XUI_USERNAME=me XUI_PASSWORD=secret XUI_PANEL_PORT=2053 XUI_WEB_BASE_PATH=abc123 \
bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)
```

These values are used only when the panel still has the default `admin` login. An existing setup is not changed.

## Install Legacy Version

**Step 1:** To install an old version, use following installation command. e.g., version `1.0.0`:

```sh
VERSION=1.0.0 && bash <(curl -Ls "https://raw.githubusercontent.com/SandBaad/Shabah/$VERSION/install.sh") $VERSION
```

## Manual Install & Upgrade

<details>
  <summary>Click for details</summary>
  
### Usage

1. Make sure the required packages are installed (the install script does this automatically, so this step is only needed for manual installs):

```sh
# Debian/Ubuntu
apt-get update && apt-get install -y wget curl tar tzdata cron ca-certificates nftables
# CentOS/Alma/Rocky/Fedora
# yum install -y wget curl tar tzdata cronie ca-certificates nftables
# Arch/Manjaro
# pacman -Syu --noconfirm wget curl tar tzdata cronie ca-certificates nftables
```

> `ca-certificates` is needed for HTTPS/TLS connections, and `nftables` is required by the per-client IP limit feature.

2. To download the latest version of the compressed package directly to your server, run the following command:

```sh
ARCH=$(uname -m)
case "${ARCH}" in
  x86_64 | x64 | amd64) XUI_ARCH="amd64" ;;
  i*86 | x86) XUI_ARCH="386" ;;
  armv8* | armv8 | arm64 | aarch64) XUI_ARCH="arm64" ;;
  armv7* | armv7) XUI_ARCH="armv7" ;;
  *) XUI_ARCH="amd64" ;;
esac

wget https://github.com/SandBaad/Shabah/releases/latest/download/x-ui-linux-${XUI_ARCH}.tar.gz
```

3. Once the compressed package is downloaded, execute the following commands to install or upgrade Shabah:

```sh
ARCH=$(uname -m)
case "${ARCH}" in
  x86_64 | x64 | amd64) XUI_ARCH="amd64" ;;
  i*86 | x86) XUI_ARCH="386" ;;
  armv8* | armv8 | arm64 | aarch64) XUI_ARCH="arm64" ;;
  armv7* | armv7) XUI_ARCH="armv7" ;;
  *) XUI_ARCH="amd64" ;;
esac
cd /root/
rm -rf x-ui/ /usr/local/shabah/
tar zxvf x-ui-linux-${XUI_ARCH}.tar.gz
mv x-ui/x-ui x-ui/shabah
chmod +x x-ui/shabah x-ui/bin/xray-linux-* x-ui/x-ui.sh
cp x-ui/x-ui.sh /usr/bin/shabah
cp -f x-ui/shabah.service /etc/systemd/system/
mv x-ui/ /usr/local/shabah
systemctl daemon-reload
systemctl enable shabah
systemctl restart shabah
```

</details>

## Install using Docker

<details>
   <summary>Click for details</summary>

### Usage

**Step 1:** Install Docker

```shell
curl -fsSL https://get.docker.com | sh
```

**Step 2:** Clone the Project Repository:

   ```sh
   git clone https://github.com/SandBaad/Shabah.git
   cd x-ui
   ```

**Step 3:** Start the Service

   ```sh
   docker compose up -d
   ```

   OR

```shell
mkdir x-ui && cd x-ui
docker run -itd \
    -p 54321:54321 -p 443:443 -p 80:80 \
    -e XRAY_VMESS_AEAD_FORCED=false \
    -v $PWD/db/:/etc/shabah/ \
    -v $PWD/cert/:/root/cert/ \
    --name x-ui --restart=unless-stopped \
    ghcr.io/sandbaad/shabah:latest
```

update to latest version

   ```sh
    cd x-ui
    docker compose down
    docker compose pull x-ui
    docker compose up -d
   ```

remove x-ui from docker 

   ```sh
    docker stop x-ui
    docker rm x-ui
    cd --
    rm -r x-ui
   ```

> Build your own image

```shell
docker build -t x-ui .
```

</details>

## Languages

- English
- Persian (فارسی, right-to-left)

## Features

- Supports protocols including VLESS, VMess, Trojan, Shadowsocks, Dokodemo-door, SOCKS, HTTP, Wireguard
- Supports XTLS protocols, including Vision and REALITY
- An advanced interface for routing traffic, incorporating PROXY Protocol, Reverse, External, and Transparent Proxy, along with Multi-Domain, SSL Certificate, and Port
- Support auto generate Cloudflare WARP using Wireguard outbound
- An interactive JSON interface for Xray template configuration
- An advanced interface for inbound and outbound configuration
- Clients page: one person, one quota and one subscription link for whichever inbounds you choose
- Shows the config a client is using now, their devices, addresses and daily usage; a device or an address can be blocked
- Online marks change by themselves, about a second after a client connects or leaves
- Tells you when a new version is out and installs it on this panel, or on all connected servers too
- Finds REALITY targets near the server or among known sites and fills in the related fields
- Clients’ traffic cap and expiration date based on first use
- Per-client IP limit that blocks connections beyond an allowed number of concurrent IPs (powered by nftables)
- Displays online clients, traffic statistics, and system status monitoring
- Deep database search
- Displays depleted clients with expired dates or exceeded traffic cap
- Subscription service with (multi)link, a page for clients, Clash/Mihomo profiles, and delivery through another server
- Client groups, sorting and changes for many clients at once
- Notifications by e-mail and Telegram
- Importing and exporting databases
- One-Click SSL certificate application and automatic renewal
- HTTPS for secure access to the web panel and subscription service (self-provided domain + SSL certificate)
- Dark/Light theme

## API Routes

The panel publishes a full **OpenAPI 3.0 description** of its API at
`{basePath}xui/API/openapi.json`, behind the same login as the API itself. It
covers every endpoint with its parameters, request bodies and response shapes,
and a test in the repository fails the build if a route is ever added or removed
without updating it — so it cannot drift from the code.

Fetch it once you have a session cookie and open it in any OpenAPI viewer, or
point a client generator at it:

```bash
curl -c cookies.txt -X POST https://example.com:2053/mypanel/login \
  -d 'username=admin&password=secret'
curl -b cookies.txt https://example.com:2053/mypanel/xui/API/openapi.json -o openapi.json
```

The table below is a quick reference for the same endpoints.

<details>
  <summary>Click for details</summary>

### Usage

- `/login` with `PUSH` user data: `{username: '', password: ''}` for login
- `/xui/API/inbounds` base for following actions:

| Method | Path                               | Action                                    |
| :----: | ---------------------------------  | ----------------------------------------- |
| `GET`  | `"/"`                              | Get all inbounds                          |
| `GET`  | `"/get/:id"`                       | Get inbound with inbound.id               |
| `POST` | `"/add"`                           | Add inbound                               |
| `POST` | `"/del/:id"`                       | Delete inbound                            |
| `POST` | `"/update/:id"`                    | Update inbound                            |
| `POST` | `"/addClient/"`                    | Add client to inbound                     |
| `POST` | `"/:id/delClient/:clientId"`       | Delete client by clientId\*               |
| `POST` | `"/updateClient/:clientId"`        | Update client by clientId\*               |
| `GET`  | `"/getClientTraffics/:email"`      | Get client's traffic                      |
| `GET`  | `"/getClientTrafficsById/:id"`     | Get client's traffic By ID                |
| `POST` | `"/:id/resetClientTraffic/:email"` | Reset client's traffic                    |
| `POST` | `"/resetAllTraffics"`              | Reset traffics of all inbounds            |
| `POST` | `"/resetAllClientTraffics/:id"`    | Reset inbound clients traffics (-1: all)  |
| `POST` | `"/delDepletedClients/:id"`        | Delete inbound depleted clients (-1: all) |
| `POST` | `"/import"`                        | Import an inbound from exported data      |
| `POST` | `"/onlines"`                       | Get online users ( list of emails )       |


- The field `clientId` should be filled by:
  - `client.id` for VMess and VLESS
  - `client.password` for Trojan
  - `client.email` for Shadowsocks


- `/xui/API/outbounds` base for following actions:

| Method | Path                               | Action                                    |
| :----: | ---------------------------------  | ----------------------------------------- |
| `GET`  | `"/"`                              | Get all outbounds                         |
| `POST` | `"/add"`                           | Add outbound                              |
| `POST` | `"/del/:id"`                       | Delete outbound                           |
| `POST` | `"/update/:id"`                    | Update outbound                           |
| `POST` | `"/setFirst/:id"`                  | Move outbound to the top of the list      |
| `POST` | `"/:id/resetTraffic"`              | Reset outbound's traffic                  |
| `POST` | `"/resetAllTraffics"`             | Reset traffics of all outbounds           |
| `POST` | `"/onlines"`                       | Get online outbound tags                  |
| `POST` | `"/test"`                          | Test outbound connectivity                |
| `POST` | `"/reverseTags"`                   | Get client reverse tags (usable as dialer)|


- `/xui/API/routing` base for following actions:

| Method | Path                               | Action                                    |
| :----: | ---------------------------------  | ----------------------------------------- |
| `GET`  | `"/"`                              | Get all routing rules                     |
| `GET`  | `"/refs"`                          | Get routing references (tags & metadata)  |
| `POST` | `"/save"`                          | Save routing rules                        |
| `POST` | `"/replaceBalancerTag"`            | Replace a balancer tag in routing rules   |


- `/xui/API/server` base for following actions:

| Method | Path                               | Action                                    |
| :----: | ---------------------------------  | ----------------------------------------- |
| `GET`  | `"/status"`                        | Get server status                         |
| `GET`  | `"/getDb"`                         | Get database backup                       |
| `GET`  | `"/createbackup"`                  | Telegram bot sends backup to admins       |
| `GET`  | `"/getConfigJson"`                 | Get config.json                           |
| `GET`  | `"/getXrayVersion"`                | Get last xray versions                    |
| `GET`  | `"/getNewVlessEnc"`                | Get new vless enc                         |
| `GET`  | `"/getNewX25519Cert"`              | Get new x25519 cert                       |
| `GET`  | `"/getNewmldsa65"`                 | Get new mldsa65                           |
| `POST` | `"/getNewEchCert"`                 | Get new ech cert                          |
| `POST` | `"/getCertHash"`                   | Get hash for provided cert                |
| `POST` | `"/getTlsPing"`                    | Get hash by TLS ping                      |
| `POST` | `"/importDB"`                      | Restore a database, within 10 minutes of the login. It is refused with `coreRefuses` when Xray does not run with it; `?anyway=1` restores it all the same |
| `POST` | `"/stopXrayService"`               | Stop xray service                         |
| `POST` | `"/restartXrayService"`            | Restart xray service                      |
| `POST` | `"/installXray/:version"`          | Install specific version of xray          |
| `POST` | `"/logs/:count"`                   | Get panel/xray logs                       |


</details>

## Environment Variables

<details>
  <summary>Click for details</summary>

### Usage

| Variable       |                      Type                      | Default       |
| -------------- | :--------------------------------------------: | :------------ |
| XUI_LOG_LEVEL  | `"debug"` \| `"info"` \| `"warn"` \| `"error"` | `"info"`      |
| XUI_DEBUG      |                   `boolean`                    | `false`       |
| XUI_BIN_FOLDER |                    `string`                    | `"bin"`       |
| XUI_DB_FOLDER  |                    `string`                    | `"/etc/shabah"` |

</details>

## SSL Certificate

<details>
  <summary>Click for details</summary>

### Cloudflare 

The admin management script has a built-in SSL certificate application for Cloudflare. To use this script to apply for a certificate, you need the following:

- Cloudflare registered email
- Cloudflare Global API Key
- The domain name has been resolved to the current server through cloudflare

**Step 1:** Run the`x-ui`command on the server's terminal and then choose `17`. Then enter the information as requested.


### Certbot

```bash
snap install core; snap refresh core
snap install --classic certbot
ln -s /snap/bin/certbot /usr/bin/certbot

certbot certonly --standalone --register-unsafely-without-email --non-interactive --agree-tos -d <Your Domain Name>
```

</details>

## Telegram Bot

<details>
  <summary>Click for details</summary>

### Usage

The web panel supports daily traffic, panel login, database backup, system status, client info, and other notification and functions through the Telegram Bot. To use the bot, you need to set the bot-related parameters in the panel, including:

- Telegram Token
- Admin Chat ID(s)
- Notification Time (in cron syntax)
- Database Backup (it holds the keys of all clients and is not encrypted, so send it only to a chat nobody else can read)
- CPU Load Threshold Notification

**Crontab Time Format**

Reference syntax:

- `*/30 * * * *` - Notify every 30 minutes, every hour
- `30 * * * * *` - Notify at the 30th second of each minute
- `0 */10 * * * *` - Notify at the start of every 10 minutes
- `@hourly` - Hourly notification
- `@daily` - Daily notification (00:00 AM)
- `@every 8h` - Notify every 8 hours

For more info about [Crontab](https://acquia.my.site.com/s/article/360004224494-Cron-time-string-format)

### Features

- Periodic reporting
- Login notifications
- CPU load threshold notifications
- Advance notifications for expiration time and traffic
- Client reporting menu with Telegram ID or username in configurations
- Anonymous traffic reports, search by UUID (VLESS/VMess) or Password (Trojan/Shadowsocks)
- Menu-based bot
- Client search by email (admin only)
- Inbound checks
- System status check
- Depleted client checks
- Backup on request and in periodic reports
- Multilingual support
</details>

## Troubleshoots

<details>
  <summary>Click for details</summary>

### Enable Traffic Usage

If you are upgrading from an older version or other forks and find that data traffic usage for clients may not work by default, follow the steps below to enable it:

**Step 1: Locate the Configuration Section**

Find the following section in the config file:

```json
  "policy": {
    "system": {
      // Other policy configurations
    }
  },
```
**Step 2: Add the Required Configuration**

Add the following section just after `"policy": {`:

```json
"levels": {
  "0": {
    "statsUserUplink": true,
    "statsUserDownlink": true
  }
},
```
**Step 3: Final Configuration**

Your final config should look like this:

```json
"policy": {
  "levels": {
    "0": {
      "statsUserUplink": true,
      "statsUserDownlink": true
    }
  },
  "system": {
    "statsInboundDownlink": true,
    "statsInboundUplink": true
  }
},
"routing": {
  // Other routing configurations
},
```
**Step 4: Save and Restart**

Save your changes and restart the Xray Service
</details>

## A Special Thanks to

- [alireza0](https://github.com/alireza0/x-ui), the project Shabah is built on
- [HexaSoftwareTech](https://github.com/HexaSoftwareTech/)
- [MHSanaei](https://github.com/MHSanaei)

## Acknowledgment

- [Loyalsoldier](https://github.com/Loyalsoldier/v2ray-rules-dat) (License: **GPL-3.0**): _The enhanced version of V2Ray routing rule._
- [Iran v2ray rules](https://github.com/chocolate4u/Iran-v2ray-rules) (License: **GPL-3.0**): _Enhanced v2ray/xray and v2ray/xray-clients routing rules with built-in Iranian domains and a focus on security and adblocking._

## Hiding the panel

Run `shabah access` on the server (also offered at the end of the install):

1. **Hidden, SSH tunnel only (recommended).** The panel listens on 127.0.0.1 only. Open it with `ssh -N -L PORT:127.0.0.1:PORT root@SERVER` (or Termius port forwarding) and browse `http://localhost:PORT`.
2. **HTTPS domain.** Caddy serves the panel on your domain at a secret path with an automatic certificate; every other request gets a plain 404.
3. **Public on the server IP.** As before; anyone can see the login page.

Passkeys work in modes 1 and 2.

## Two-step verification

Turn it on in **Panel Settings → Security**: scan the QR code with your authenticator app, enter one code, and save the 10 backup codes somewhere safe.

Lost your phone and your backup codes? On the server, run `shabah` and choose **Reset Username & Password** (it will ask whether to turn off two-step verification too), or run:

```sh
shabah setting -resetTwoFactor
```

---

<div dir="rtl" id="فارسی">

## فارسی

**Shabah** یک پنل رایگان Xray برای کسانی است که سرور خودشان را دارند: یک پنل برای ساختن کاربر، دادن لینک سابسکریپشن و دور نگه داشتن سرورها از دید. بر پایه‌ی [alireza0/x-ui](https://github.com/alireza0/x-ui) ساخته شده و همه‌ی امکانات آن را دارد. بدون تبلیغ، فقط برای لینوکس، با زبان فارسی و انگلیسی.

**تانل هوشمند** (نسخه‌ی ۱٫۲۰)
- تانل بین سرور ایران و سرور خارج پنج روش دارد: GRE، شبیه باز کردن یک سایت واقعی (REALITY)، QUIC درهم، شبیه تماس اینترنتی، و داخل پینگ
- کاربری که از سرور ایران وارد می‌شود، در پنل اصلی با IP خودش دیده می‌شود، نه IP سرور ایران. این IP رمزشده فرستاده می‌شود. (۱.۲۱)
- سرور ایران همه را چک می‌کند و اگر یکی بسته شود، ظرف چند ثانیه خودش می‌رود روی بعدی. یک دکمه دارد که خاموشش کنید و روش را خودتان انتخاب کنید
- سرور خارج هیچ پورت عمومی تازه‌ای باز نمی‌کند. کلیدها و پورت‌ها برای هر دو سروری فرق دارد

**سرور پشتیبان** (نسخه‌ی ۱٫۲۰)
- یک سرور خارج، کپی زنده‌ی سرور اصلی است: همان کانفیگ‌ها، کاربرها، کلیدها، قانون‌ها و لینک‌ها، با یک حجم مشترک
- «همیشه فعال» همراه سرور اصلی کار می‌کند. «خواب» به کسی سرویس نمی‌دهد تا سرور اصلی بمیرد یا آی‌پی‌اش در ایران بسته شود، بعد خودش بیدار می‌شود
- کاربری که از سرور ایران رد می‌شود لازم نیست کاری بکند. بقیه باید برنامه‌ای داشته باشند که بهترین سرور را خودش انتخاب کند
- اگر سرور اصلی برای همیشه از دست برود، پشتیبان می‌تواند خودش یک پنل کامل شود
- آی‌پی سرور اصلی فیلتر شد؟ با یک دکمه همه با همان لینک ساب به پشتیبان می‌روند. رکورد DNS را خودتان عوض می‌کنید یا پنل از راه Cloudflare، و پنل از همه‌جا چک می‌کند که رسیده باشد، از سرورهای ایران هم (۱٫۲۷)
- اگر قرار نیست برگردید، جای دو سرور عوض می‌شود: پشتیبان با همه‌ی کاربرها، تانل‌ها و تنظیمات پنل اصلی می‌شود و قبلی پشتیبانش. هر چند بار که بخواهید (۱٫۲۷)

**شبکه‌ی سرورها**
- اضافه کردن سرور با کد یک‌بارمصرف و تأیید با اثر انگشت سرور
- مسیرها کاربر را از سرور ایران به سرور خارج می‌رسانند. اگر پنل اصلی در دسترس نباشد، با آخرین تنظیمات کار می‌کنند
- پنل سرورهای زیرمجموعه فقط یک صفحه است. سرور ایران نه کانفیگ نگه می‌دارد نه هسته‌ای برای کاربرها اجرا می‌کند
- نسخه‌ی Xray را روی پنل اصلی عوض کنید، بقیه یکی‌یکی همان را می‌گیرند. اگر سروری بالا نیاید، به قبلی برمی‌گردد
- بعد از آپدیت پنل اصلی، می‌پرسد بقیه هم آپدیت شوند یا نه. نسخه را از خود پنل اصلی می‌گیرند و سرور ایران به گیت‌هاب نیازی ندارد

**تبلیغ، کودک و فهرست‌ها**
- بستن تبلیغ روی سرور، برای همه یا فقط هر کس که بخواهد. کاربر چیزی نصب نمی‌کند. تبلیغ‌های داخل یوتیوب می‌مانند
- بستن سایت‌های بزرگسال برای کاربرهایی که انتخاب می‌کنید
- قانون‌های آماده: بستن همه‌ی اتصال‌ها به ایران، چین یا روسیه، و بستن سایت‌های خطرناک
- همه‌ی فهرست‌ها یک‌جا، با یک دکمه برای به‌روز کردن همه، بدون قطع شدن کسی

**کاربرها**
- هر نفر یک‌جا: کانفیگ‌ها، حجم و تاریخ مشترک، دستگاه‌ها، آی‌پی‌ها و مصرف هر روز. دستگاه قدیمی را می‌شود بست
- مصرف تا وقتی کاربر حذف نشده می‌ماند، حتی اگر کانفیگی از او گرفته شود
- هر کاربر همین الان روی کدام کانفیگ است، با سرعت زنده. گروه‌بندی، مرتب کردن و تغییر چند کاربر با هم
- هر کاربر با لینک سابسکریپشن خودش یک صفحه دارد: حجم، تاریخ، QR و برنامه‌ها

**نبض شبکه: زود فهمیدن فیلترینگ**
- پنل می‌بیند که اتصال‌های یک اپراتور باز می‌شوند ولی یخ می‌زنند، کسی از داخل ایران در می‌زند، یا شبکه‌های ایران از نقشه‌ی اینترنت جهان ناپدید می‌شوند، و می‌گوید چرا نگران است
- کاربرها هیچ کاری نمی‌کنند و همه‌چیز روی سرور خودتان می‌ماند
- یک نقشه راه هر اپراتور تا سرور شما را، از هر سرور داخل ایران، نشان می‌دهد و اینکه کجا می‌ایستد.
- می‌تواند یاد بگیرد یک دقیقه‌ی معمولی روی سرور شما چه شکلی است، با مدل‌های سبکی که روی خود سرور اجرا می‌شوند، و وقتی فرق کرد بگوید. تا روشنش نکنید خاموش است. (1.28)

**امنیت و مخفی ماندن**
- پنل از اول مخفی نصب می‌شود (فقط از طریق تانل SSH). با `shabah access` می‌شود دامنه‌ی HTTPS با مسیر مخفی یا حالت عمومی را انتخاب کرد
- ورود با اثر انگشت یا Face ID، ورود دومرحله‌ای با ۱۰ کد پشتیبان، و قفل شدن IP بعد از چند تلاش اشتباه
- پورت پنل، مسیر پنل و آدرس سابسکریپشن برای هر نصب تصادفی است. رمز پنل ذخیره نمی‌شود، فقط اثر آن (hash) نگه داشته می‌شود
- با خروج، عوض کردن رمز، تغییر ورود دومرحله‌ای یا بازیابی بکاپ، ورودهای قبلی باطل می‌شوند
- دستگاه‌ها و آدرس‌های کاربرها ۹۰ روز نگه داشته می‌شوند و سایت‌های بازشده ثبت نمی‌شوند. برای پیدا کردن اسم شبکه‌ی یک آدرس، فقط قسمت اول آن به Team Cymru فرستاده می‌شود

**ظاهر، نصب و اجرا**
- سیاه و سفید، تیره و روشن، برای کامپیوتر و گوشی، فارسی کامل و راست‌به‌چپ
- کنار 3x-ui یا x-ui دیگر نصب می‌شود و به آن‌ها دست نمی‌زند
- آپدیت قبل از جایگزینی چک می‌شود و اگر بالا نیاید خودکار به نسخه‌ی قبلی برمی‌گردد
- بکاپ موقع بازیابی اول امتحان می‌شود. اگر Xray با آن بالا نیاید، همه‌چیز مثل قبل برمی‌گردد و پنل دلیلش را می‌گوید
- بکاپ تلگرام رمزگذاری نشده و کلید همه‌ی کاربرها در آن است. فقط به چتی بفرستید که کس دیگری نمی‌بیند
- فایروال هوشمند (`shabah firewall`) که ufw را ریست نمی‌کند

**نصب و به‌روزرسانی:**

</div>

```sh
bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)
```

<div dir="rtl">

بعد از نصب، با دستور `shabah` منوی مدیریت پنل باز می‌شود. ورود دو مرحله‌ای از **تنظیمات پنل ← امنیت** روشن می‌شود. اگر گوشی و کدهای پشتیبان را گم کردید، روی سرور این دستور را بزنید:

</div>

```sh
shabah setting -resetTwoFactor
```

## Server network: Iran entry to exit abroad

1. On the main panel open **Servers → Add server**, pick the role (entry, exit or backup) and a name.
2. Run the shown command on the new server and paste the code when it asks (`shabah node join` if Shabah is already installed there).
3. Compare the fingerprint on that server with the one in the panel and approve it.
4. Under **Routes → Add route** choose the entry server and a port, then the exit server and the port of its inbound.
5. The route shows a tunnel address. Set it as the **Listen IP** of that inbound; links and subscriptions then get the address of the entry server by themselves. For a route of the type *Direct*, add the entry server under **External Proxy** in the inbound.
6. For a backup, tap a server abroad on the same page and choose **Always on** or **Asleep**. There is nothing to save: the panel copies everything, tries Xray there, checks that your entry servers reach it and opens a website through it. A log shows each step, and what to do if one fails.
7. When the address of the main server is blocked, press **Serve from the backup** on the Servers page. The subscription link needs a domain for this. Afterwards **Make the backup the main panel** lets the two change places; log in to the panel of that server from then on.

The entry server only passes the bytes on: users, traffic limits and the inbound stay on the exit server. Make sure the route port is open on the entry server's firewall or provider panel.

## Running next to 3x-ui or another x-ui

Shabah installs as its own service (`shabah`) in `/usr/local/shabah`, keeps its data in `/etc/shabah`, and uses its own Xray API and subscription ports, so it can run on a server that already has 3x-ui or x-ui without touching them. Only make sure the two panels do not use the same inbound ports. Installs from version 1.3.0 and older (which used the `x-ui` name) are moved automatically on update. The command is `shabah` (the old `x-ui` shortcut is removed on update).

The smart firewall never resets ufw. If ufw is already active, Shabah only adds its own ports. If ufw keeps the port of a new inbound closed, the panel tells you and opens it with one button. If the server runs tunnels (GRE, IPIP, WireGuard) or Docker, Shabah will not turn on a block-everything firewall.

