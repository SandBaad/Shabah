<p align="center">
  <img src="./media/shabah-banner.png" alt="Shabah" width="100%">
</p>

<h1 align="center">Shabah · شبح</h1>
<p align="center"><b>A quiet, modern web panel for Xray. Free, open source, no ads.</b></p>

<p align="center">
  <a href="https://github.com/SandBaad/Shabah/releases"><img src="https://img.shields.io/github/v/release/SandBaad/Shabah.svg" alt="Release"></a>
  <a href="https://github.com/SandBaad/Shabah/releases"><img src="https://img.shields.io/github/downloads/SandBaad/Shabah/total.svg" alt="Downloads"></a>
  <a href="https://www.gnu.org/licenses/gpl-3.0.en.html"><img src="https://img.shields.io/badge/license-GPL%20V3-blue.svg" alt="License"></a>
</p>

<p align="center"><a href="#فارسی">فارسی</a> · <a href="#install--upgrade">Install</a> · <a href="#whats-new-in-shabah">What's new</a></p>

> **Disclaimer:** This project is for personal learning and communication. Please do not use it for illegal purposes.

Shabah is based on [alireza0/x-ui](https://github.com/alireza0/x-ui) and keeps everything it can do. On top of that it has a new look and stronger login security. It has no ads, no sponsor banners and no tracking.

## What's new in Shabah

- **New interface:** the "Moonfog" design, dark by default with a light "mist" mode, built for phones first (bottom tab bar, no overlapping elements).
- **New overview:** a live network chart, resource rings, Xray and server cards, and shortcuts.
- **Passkeys:** sign in with fingerprint, Face ID or your device lock when the panel is opened over HTTPS with a domain or through localhost (SSH tunnel). Choose passkey-first or side-by-side login.
- **Two-step verification (TOTP):** works with Google Authenticator, Aegis, Microsoft Authenticator or 1Password. You get 10 one-time backup codes, and a used code can't be reused.
- **Login protection:** an IP is locked after repeated wrong passwords or codes (5 tries and 15 minutes by default, both adjustable). You can see blocked addresses and unblock them. Fake `X-Forwarded-For` headers can't get around it.
- **Safer logs:** wrong passwords are no longer written to the log.
- **No ads:** the donate links and sponsor content are gone.

<p align="center">
  <img src="./media/preview-dashboard.jpg" alt="Overview" width="49%">
  <img src="./media/preview-security.jpg" alt="Security settings" width="49%">
</p>
<p align="center"><img src="./media/preview-mobile.jpg" alt="On a phone" width="90%"></p>

## Quick Overview
| Features                               |      Enable?       |
| -------------------------------------- | :----------------: |
| Multi-Protocol                         | :heavy_check_mark: |
| Multi-Language                         | :heavy_check_mark: |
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
- Chinese
- Farsi
- Russian
- Vietnamese

## Features

- Supports protocols including VLESS, VMess, Trojan, Shadowsocks, Dokodemo-door, SOCKS, HTTP, Wireguard
- Supports XTLS protocols, including Vision and REALITY
- An advanced interface for routing traffic, incorporating PROXY Protocol, Reverse, External, and Transparent Proxy, along with Multi-Domain, SSL Certificate, and Port
- Support auto generate Cloudflare WARP using Wireguard outbound
- An interactive JSON interface for Xray template configuration
- An advanced interface for inbound and outbound configuration
- Clients’ traffic cap and expiration date based on first use
- Per-client IP limit that blocks connections beyond an allowed number of concurrent IPs (powered by nftables)
- Displays online clients, traffic statistics, and system status monitoring
- Deep database search
- Displays depleted clients with expired dates or exceeded traffic cap
- Subscription service with (multi)link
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
| `POST` | `"/importDB"`                      | Import database to x-ui                   |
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
- Database Backup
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

Lost your phone and your backup codes? On the server, run `x-ui` and choose **Reset Username & Password** (it will ask whether to turn off two-step verification too), or run:

```sh
shabah setting -resetTwoFactor
```

---

<div dir="rtl" id="فارسی">

## فارسی

**شبح** یک پنل وب ساده و مدرن برای Xray است؛ رایگان، متن‌باز و بدون تبلیغ. بر پایه‌ی [alireza0/x-ui](https://github.com/alireza0/x-ui) ساخته شده و همه‌ی امکانات آن را دارد.

**چه چیزهایی اضافه شده:**

- ظاهر جدید «Moonfog»، تیره به‌طور پیش‌فرض با حالت روشن، طراحی‌شده اول برای گوشی
- داشبورد جدید با نمودار زنده‌ی شبکه، مصرف منابع، وضعیت Xray و سرور
- ورود با اثر انگشت (Passkey) روی دامنه‌ی HTTPS یا localhost
- ورود دو مرحله‌ای با Google Authenticator یا Aegis، همراه ۱۰ کد پشتیبان یک‌بارمصرف
- محافظت از ورود: قفل شدن IP بعد از چند رمز یا کد اشتباه، با امکان آزاد کردن دستی
- مخفی کردن پنل با `shabah access`: فقط تانل SSH، یا دامنه‌ی HTTPS که بقیه‌ی درخواست‌ها رو ۴۰۴ می‌ده
- رمزهای اشتباه دیگر در لاگ ثبت نمی‌شوند
- بدون تبلیغ و بدون لینک حمایت مالی

**نصب و به‌روزرسانی:**

</div>

```sh
bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)
```

<div dir="rtl">

بعد از نصب، با دستور `x-ui` منوی مدیریت پنل باز می‌شود. ورود دو مرحله‌ای از **تنظیمات پنل ← امنیت** روشن می‌شود. اگر گوشی و کدهای پشتیبان را گم کردید، روی سرور این دستور را بزنید:

</div>

```sh
shabah setting -resetTwoFactor
```

## Running next to 3x-ui or another x-ui

Shabah installs as its own service (`shabah`) in `/usr/local/shabah`, keeps its data in `/etc/shabah`, and uses its own Xray API and subscription ports, so it can run on a server that already has 3x-ui or x-ui without touching them. Only make sure the two panels do not use the same inbound ports. Installs from version 1.3.0 and older (which used the `x-ui` name) are moved automatically on update; the `x-ui` command keeps working as a shortcut when no other panel owns it.

The smart firewall never resets ufw. If ufw is already active, Shabah only adds its own ports. If the server runs tunnels (GRE, IPIP, WireGuard) or Docker, Shabah will not turn on a block-everything firewall.

