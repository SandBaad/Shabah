#!/bin/bash

# ---------- how it looks (the same lines are in install.sh and x-ui.sh) ----------
UI_TTY=0; [[ -t 1 && "${TERM:-dumb}" != "dumb" ]] && UI_TTY=1
if [[ $UI_TTY == 1 && -z "${NO_COLOR}" ]]; then
    red=$'\033[31m'; green=$'\033[32m'; yellow=$'\033[33m'; bold=$'\033[1m'; dim=$'\033[2m'; plain=$'\033[0m'
else
    red=''; green=''; yellow=''; bold=''; dim=''; plain=''
fi
# the text console of a server has blocks, but no ticks or thin lines
if [[ $UI_TTY == 1 && "$TERM" != "linux" ]]; then
    UI_FINE=1; ui_ok='✓'; ui_no='✗'; ui_dot='●'; ui_ask='›'; ui_line='━'; ui_edge='┃'; ui_sep='·'; ui_to='→'; ui_thin='─'; ui_down='↓'; ui_up='↑'
    ui_spin=('⠋' '⠙' '⠹' '⠸' '⠼' '⠴' '⠦' '⠧' '⠇' '⠏')
else
    UI_FINE=0; ui_ok='+'; ui_no='x'; ui_dot='*'; ui_ask='>'; ui_line='='; ui_edge='|'; ui_sep='-'; ui_to='->'; ui_thin='-'; ui_down='in'; ui_up='out'
    ui_spin=('|' '/' '-' '\')
fi
UI_LOG="${UI_LOG:-/dev/null}"

ui_cols() {
    local c
    c=$(stty size 2>/dev/null </dev/tty | awk '{print $2}')
    [[ "$c" =~ ^[0-9]+$ && $c -gt 0 ]] || c=80
    echo "$c"
}
ui_cursor() { [[ $UI_TTY == 1 ]] && printf '\033[?25%s' "$1"; }
ui_good() { printf '  %s%s%s %s\n' "$green" "$ui_ok" "$plain" "$*"; }
ui_bad() { printf '  %s%s%s %s\n' "$red" "$ui_no" "$plain" "$*"; }
ui_note() { printf '  %s!%s %s\n' "$yellow" "$plain" "$*"; }
ui_fact() { printf '  %s%s%s %s%-10s%s %s\n' "$dim" "$ui_edge" "$plain" "$dim" "$1" "$plain" "${bold}$2${plain}"; }

# the ghost for this terminal: ghost, name and w, which the caller declares.
# w is in columns; without a UTF-8 locale bash counts bytes
ui_ghost() {
    local wide=0
    name='S  H  Λ  B  Λ  H'; w=16
    [[ $(ui_cols) -ge 74 ]] && wide=1
    if [[ $UI_FINE == 0 ]]; then
        name='S  H  A  B  A  H'
        ghost=(
            '    ▄▄████▄▄    '
            '  ▄██▀▀  ▀▀██▄  '
            ' ██▀        ▀██ '
            ' ██          ██ '
            ' ██          ██ '
            ' ██          ██ '
            ' ██  ▄▄   ▄▄ ▀▀ '
            ' ██▄█▀▀█▄█▀▀█▄  '
            ' ██▀    ▀    ▀  '
        )
    elif [[ $wide == 1 ]]; then
        w=17
        ghost=(
            '   ⢀⣤⣶⡾⠿⠿⠿⢷⣶⣤⡀   '
            ' ⢀⣴⡿⠋⠁     ⠈⠙⢿⣦⡀ '
            '⢠⣿⠏           ⠹⣿⡄'
            '⣾⡏             ⢹⣷'
            '⣿⡇             ⢸⣿'
            '⣿⡇             ⢸⣿'
            '⣿⡇             ⢸⣿'
            '⣿⡇             ⢸⣿'
            '⣿⡇ ⢀⣀     ⢀⣀     '
            '⣿⣧⣴⡿⠻⣷⣄⡀⣀⣴⡿⠻⣷⣄   '
            '⢿⠟⠉  ⠈⠻⢿⡿⠋  ⠈⠛⠁  '
        )
    else
        name='S H Λ B Λ H'; w=13
        ghost=(
            '  ⣠⣴⠾⠛⠛⠛⠷⣦⣄  '
            '⢀⣾⠋       ⠙⣷⡀'
            '⣾⠃         ⠘⣷'
            '⣿           ⣿'
            '⣿           ⣿'
            '⣿           ⡿'
            '⣿⢀⣤⣦⣀  ⣠⣶⣄   '
            '⢿⠟⠉⠈⠙⢷⡾⠋ ⠙⠗  '
        )
    fi
}

# the ghost, with the name and the given lines beside it
ui_logo() {
    local ghost side name i w
    ui_ghost
    local rows=${#ghost[@]}
    side=('' "${bold}${name}${plain}" '' "$@")
    [[ ${#side[@]} -gt $rows ]] && rows=${#side[@]}
    echo
    ui_cursor l
    for ((i = 0; i < rows; i++)); do
        [[ -n "${ghost[i]}" ]] || printf -v 'ghost[i]' '%*s' "$w" ''
        printf '   %s%s%s    %s\n' "$bold" "${ghost[i]}" "$plain" "${side[i]}"
    done
    ui_cursor h
    echo
}

# ui_run "what is done" command...: a turning wheel, then a tick or a cross.
# What the command prints goes to $UI_LOG.
ui_run() {
    local text="$1" pid code i=0; shift
    if [[ $UI_TTY == 0 ]]; then
        "$@" >>"$UI_LOG" 2>&1 </dev/null; code=$?
    else
        "$@" >>"$UI_LOG" 2>&1 </dev/null &
        pid=$!
        ui_cursor l
        trap 'kill '"$pid"' 2>/dev/null; ui_cursor h; echo; exit 130' INT TERM
        while kill -0 "$pid" 2>/dev/null; do
            printf '\r  %s %s' "${ui_spin[i++ % ${#ui_spin[@]}]}" "$text"
            sleep 0.1
        done
        wait "$pid"; code=$?
        trap - INT TERM
        printf '\r\033[K'
        ui_cursor h
    fi
    if [[ $code == 0 ]]; then ui_good "$text"; else ui_bad "$text"; fi
    return $code
}

# ui_bar percent "right side"
ui_bar() {
    local w=30 i full='' rest=''
    [[ $(ui_cols) -lt 60 ]] && w=18
    local n=$(($1 * w / 100))
    for ((i = 0; i < w; i++)); do if ((i < n)); then full+="$ui_line"; else rest+="$ui_line"; fi; done
    printf '\r\033[K    %s%s%s%s%s %3d%%  %s%s%s' "$bold" "$full" "$plain$dim" "$rest" "$plain" "$1" "$dim" "$2" "$plain"
}

# ui_fetch "what" url file
ui_fetch() {
    local text="$1" url="$2" out="$3" size=0 have pid code i=0
    if [[ $UI_TTY == 0 ]]; then
        curl -fsSL --retry 3 -o "$out" "$url"; code=$?
    else
        curl -fsSL --retry 3 -D "$out.head" -o "$out" "$url" 2>>"$UI_LOG" &
        pid=$!
        ui_cursor l
        trap 'kill '"$pid"' 2>/dev/null; ui_cursor h; echo; exit 130' INT TERM
        printf '  %s %s\n' "$ui_ask" "$text"
        while kill -0 "$pid" 2>/dev/null; do
            [[ $size -gt 0 || ! -f "$out.head" ]] || size=$(tr -d '\r' 2>/dev/null <"$out.head" | awk 'tolower($1) == "content-length:" && $2 > 0 {n = $2} END {print n + 0}')
            have=$(stat -c %s "$out" 2>/dev/null || echo 0)
            if [[ $size -gt 0 ]]; then
                ui_bar $((have >= size ? 100 : have * 100 / size)) "$((have / 1048576)) of $((size / 1048576)) MB"
            else
                printf '\r    %s %s MB' "${ui_spin[i++ % ${#ui_spin[@]}]}" "$((have / 1048576))"
            fi
            sleep 0.15
        done
        wait "$pid"; code=$?
        rm -f "$out.head"
        trap - INT TERM
        printf '\r\033[K\033[1A\r\033[K'
        ui_cursor h
    fi
    if [[ $code == 0 ]]; then ui_good "$text"; else ui_bad "$text"; fi
    return $code
}
# ---------- end of how it looks ----------

cur_dir=$(pwd)

# check root
[[ $EUID -ne 0 ]] && ui_bad "Run this as root (sudo -i first)" && exit 1

# Check OS and set release variable
if [[ -f /etc/os-release ]]; then
    source /etc/os-release
    release=$ID
elif [[ -f /usr/lib/os-release ]]; then
    source /usr/lib/os-release
    release=$ID
else
    echo "Failed to check the system OS, please contact the author!" >&2
    exit 1
fi

arch() {
    case "$(uname -m)" in
    x86_64 | x64 | amd64) echo 'amd64' ;;
    i*86 | x86) echo '386' ;;
    armv8* | armv8 | arm64 | aarch64) echo 'arm64' ;;
    armv7* | armv7 | arm) echo 'armv7' ;;
    armv6* | armv6) echo 'armv6' ;;
    armv5* | armv5) echo 'armv5' ;;
    s390x) echo 's390x' ;;
    *) ui_bad "Shabah does not run on this kind of processor" && rm -f install.sh && exit 1 ;;
    esac
}

# The tools it takes. Where they are all there, as at every update, nothing is
# installed; the package lists of a server can take minutes.
install_dependencies() {
    export DEBIAN_FRONTEND=noninteractive
    local c missing=0
    for c in wget curl tar nft crontab; do command -v $c >/dev/null 2>&1 || missing=1; done
    [[ -d /etc/ssl/certs && -d /usr/share/zoneinfo && $missing == 0 ]] && return 0
    case "${release}" in
    ubuntu | debian | armbian)
        apt-get update && apt-get install -y -q wget curl tar tzdata cron ca-certificates nftables
        ;;
    centos | almalinux | rocky | ol)
        yum -y update && yum install -y -q wget curl tar tzdata cronie ca-certificates nftables
        ;;
    fedora | amzn)
        dnf -y update && dnf install -y -q wget curl tar tzdata cronie ca-certificates nftables
        ;;
    arch | manjaro | parch)
        pacman -Syu && pacman -Syu --noconfirm wget curl tar tzdata cronie ca-certificates nftables
        ;;
    opensuse-tumbleweed)
        zypper refresh && zypper -q install -y wget curl tar timezone cron ca-certificates nftables
        ;;
    *)
        apt-get update && apt install -y -q wget curl tar tzdata cron ca-certificates nftables
        ;;
    esac
}

gen_random_string() {
    local length="$1"
    local random_string=$(LC_ALL=C head -c 8192 /dev/urandom | tr -dc 'a-zA-Z0-9' | head -c "$length")
    echo "$random_string"
}

# Shabah lives in its own places, so it can sit next to 3x-ui or another x-ui
INSTALL_DIR=/usr/local/shabah
DATA_DIR=/etc/shabah
BACKUP_DIR=/usr/local/shabah-backup
BIN=${INSTALL_DIR}/shabah
UNIT=/etc/systemd/system/shabah.service
CMD=/usr/bin/shabah
FRESH=0

is_old_shabah() {
    [[ -d /usr/local/x-ui ]] && grep -qs "SandBaad/Shabah" /usr/local/x-ui/x-ui.sh /usr/bin/x-ui
}

# Shabah 1.3.0 and older installed itself as "x-ui". Move it to its own name once.
move_old_shabah() {
    is_old_shabah || return 0
    if [[ -d ${INSTALL_DIR} ]]; then
        ui_note "Both an old (x-ui) and a new (shabah) Shabah exist. The new one stays."
        return 0
    fi
    systemctl stop x-ui 2>/dev/null
    systemctl disable x-ui 2>/dev/null
    rm -f /etc/systemd/system/x-ui.service
    systemctl daemon-reload
    if [[ -f /etc/x-ui/x-ui.db && ! -f ${DATA_DIR}/x-ui.db ]]; then
        mkdir -p ${DATA_DIR}
        cp -a /etc/x-ui/. ${DATA_DIR}/ || { ui_bad "Could not copy /etc/x-ui"; exit 1; }
        mv /etc/x-ui /etc/x-ui.moved-to-shabah
    fi
    mv /usr/local/x-ui ${INSTALL_DIR}
    [[ -f ${INSTALL_DIR}/x-ui && ! -f ${BIN} ]] && mv ${INSTALL_DIR}/x-ui ${BIN}
    grep -qs "SandBaad/Shabah" /usr/bin/x-ui && rm -f /usr/bin/x-ui
    ui_good "Shabah has its own name now. The command is: shabah"
}

note_other_panels() {
    if [[ -d /usr/local/x-ui || -f /etc/systemd/system/x-ui.service ]] && ! is_old_shabah; then
        ui_note "Another x-ui panel is installed here. Shabah goes next to it and does not touch it."
        ui_note "The two must not use the same inbound ports."
    fi
}

config_after_install() {
    local shown=$(${BIN} setting -show true 2>/dev/null)
    local existing_username=$(grep -Eo 'username: .+' <<<"$shown" | awk '{print $2}')
    local existing_password=$(grep -Eo 'password: .+' <<<"$shown" | awk '{print $2}')
    local existing_webBasePath=$(grep -Eo 'webBasePath: .+' <<<"$shown" | awk '{print $2}')

    if [[ ${#existing_webBasePath} -lt 4 ]]; then
        if [[ "$existing_username" == "admin" && "$existing_password" == "admin" ]]; then
            local config_webBasePath="${XUI_WEB_BASE_PATH:-$(gen_random_string 15)}"
            local config_username="${XUI_USERNAME:-$(gen_random_string 10)}"
            local config_password="${XUI_PASSWORD:-$(gen_random_string 10)}"
            local config_port="${XUI_PANEL_PORT}"

            if [[ -n "${config_port}" ]]; then
                :
            elif [[ "${XUI_NONINTERACTIVE}" != "1" ]] && read -rp "  ${ui_ask} Choose the panel's port yourself? A random one is safer ${dim}[y/N]${plain} " config_confirm \
                && [[ "${config_confirm}" == "y" || "${config_confirm}" == "Y" ]]; then
                read -rp "  ${ui_ask} Port: " config_port
            else
                local config_port=$(shuf -i 20000-62000 -n 1)
            fi

            ${BIN} setting -username "${config_username}" -password "${config_password}" -port "${config_port}" -webBasePath "${config_webBasePath}" >/dev/null 2>&1
            # 2096 is the default of every x-ui flavour; pick our own
            ${BIN} setting -subPort "$(shuf -i 20000-62000 -n 1)" >/dev/null 2>&1
            CARD_USER="$config_username"; CARD_PASS="$config_password"; CARD_PORT="$config_port"; CARD_PATH="$config_webBasePath"
        else
            local config_webBasePath=$(gen_random_string 15)
            ${BIN} setting -webBasePath "${config_webBasePath}" >/dev/null 2>&1
            CARD_PATH="$config_webBasePath"
        fi
    else
        if [[ "$existing_username" == "admin" && "$existing_password" == "admin" ]]; then
            local config_username=$(gen_random_string 10)
            local config_password=$(gen_random_string 10)

            ${BIN} setting -username "${config_username}" -password "${config_password}" >/dev/null 2>&1
            CARD_USER="$config_username"; CARD_PASS="$config_password"
        fi
    fi

    ${BIN} migrate >>"$UI_LOG" 2>&1
}

# what the owner has to keep, easy to copy: nothing after it on the line
CARD_USER=''; CARD_PASS=''; CARD_PORT=''; CARD_PATH=''
show_card() {
    [[ -n "$CARD_USER$CARD_PATH" ]] || return 0
    echo
    printf '  %sYour login%s %s(new, keep it safe)%s\n\n' "$bold" "$plain" "$dim" "$plain"
    [[ -n "$CARD_USER" ]] && ui_fact "Username" "$CARD_USER" && ui_fact "Password" "$CARD_PASS"
    [[ -n "$CARD_PORT" ]] && ui_fact "Port" "$CARD_PORT"
    [[ -n "$CARD_PATH" ]] && ui_fact "Path" "/$CARD_PATH/"
    echo
    printf '  %sKeep it: it is not shown again. Forgotten? Menu entry 5 makes a new one.%s\n' "$dim" "$plain"
}

# Fresh installs choose how the panel is reached before it starts for the first time,
# so it is never public by accident. Updates keep the previous choice.
ACCESS=""
choose_access() {
    [[ $FRESH == 1 ]] || return 0
    ACCESS="${XUI_ACCESS:-}"
    if [[ -z "$ACCESS" && "${XUI_NONINTERACTIVE}" != "1" && -t 0 ]]; then
        echo
        printf '  %sHow do you want to reach the panel?%s\n\n' "$bold" "$plain"
        printf '   %s1%s Hidden, through SSH only %s(recommended)%s\n' "$green" "$plain" "$dim" "$plain"
        printf '   %s2%s Through a domain with HTTPS\n' "$green" "$plain"
        printf '   %s3%s On the server IP, for everybody to see\n\n' "$green" "$plain"
        read -rp "  ${ui_ask} Your choice ${dim}[1]${plain} " acc
        case "$acc" in
            2) ACCESS=domain ;;
            3) ACCESS=public ;;
            *) ACCESS=private ;;
        esac
    fi
    [[ -z "$ACCESS" ]] && ACCESS=private
    if [[ "$ACCESS" != "public" ]]; then
        ${BIN} setting -listenIP 127.0.0.1 >/dev/null 2>&1
    fi
}

# is_whole FILE URL [VERSION]: the file has the checksum that was published beside
# it. Only versions before 1.8.0 have none; for all others a missing one is a
# reason to stop, like any other answer but the checksum.
is_whole() {
    local want code v="${3#v}"
    want=$(curl -sSL --retry 3 -w '\n%{http_code}' "$2" 2>/dev/null) || want=$'\n000'
    code=${want##*$'\n'}
    if [[ $code == 404 && -n "$v" && "$v" != 1.8.0 && "$(printf '%s\n' "$v" 1.8.0 | sort -V | head -1)" == "$v" ]]; then
        ui_note "This version is from before checksums were published"
        return 0
    fi
    want=$(grep -oiE '[0-9a-f]{64}' <<<"${want%$'\n'*}" | head -1 | tr 'A-F' 'a-f')
    [[ $code == 200 && -n "$want" ]] || { ui_bad "The checksum of the download could not be fetched"; return 1; }
    [[ "$(sha256sum "$1" | cut -d' ' -f1)" == "$want" ]] || { ui_bad "The download is damaged: its checksum is another one"; return 1; }
}

restore_backup() {
    ui_bad "The new version did not start. The previous one comes back."
    systemctl stop shabah 2>/dev/null
    rm -rf ${INSTALL_DIR}
    mv ${BACKUP_DIR} ${INSTALL_DIR}
    if [[ -f ${INSTALL_DIR}/x-ui.db ]]; then
        # what a crash of the new version left beside the database belongs to its own, not to this one
        rm -f ${DATA_DIR}/x-ui.db-journal ${DATA_DIR}/x-ui.db-wal ${DATA_DIR}/x-ui.db-shm
        for f in x-ui.db-journal x-ui.db-wal x-ui.db; do
            [[ -f ${INSTALL_DIR}/$f ]] && mv -f ${INSTALL_DIR}/$f ${DATA_DIR}/$f
        done
    fi
    # the service and the command as they were; from before 1.26.1 there are only the ones it came with
    if [[ -f ${INSTALL_DIR}/was.service ]]; then mv -f ${INSTALL_DIR}/was.service ${UNIT}
    elif [[ -f ${INSTALL_DIR}/shabah.service ]]; then cp -f ${INSTALL_DIR}/shabah.service ${UNIT}; fi
    if [[ -f ${INSTALL_DIR}/was.cmd ]]; then mv -f ${INSTALL_DIR}/was.cmd ${CMD}
    elif [[ -f ${INSTALL_DIR}/x-ui.sh ]]; then cp -f ${INSTALL_DIR}/x-ui.sh ${CMD}; fi
    chmod +x ${CMD}
    systemctl daemon-reload
    systemctl start shabah
}

start_and_wait() {
    systemctl start shabah
    local i
    for i in $(seq 1 15); do
        sleep 1
        systemctl is-active --quiet shabah && return 0
    done
    return 1
}

install_shabah() {
    if [[ -e ${BACKUP_DIR}/ ]]; then
        if [[ "${XUI_NONINTERACTIVE}" == "1" ]]; then
            restore_confirm="n"
        else
            read -rp "  ${ui_ask} An installation was cut off here. Bring the previous version back? ${dim}[y/N]${plain} " restore_confirm
        fi
        if [[ "${restore_confirm}" == "y" || "${restore_confirm}" == "Y" ]]; then
            restore_backup
            ui_good "The previous version is back and running"
            exit 0
        fi
        rm -rf ${BACKUP_DIR}
    fi

    local tmp=$(mktemp -d)
    local arch=$(arch)
    if [ "$1" == "dev" ]; then
        # the newest release of all, test versions included
        last_version=$(curl -Ls "https://api.github.com/repos/SandBaad/Shabah/releases?per_page=30" | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/' | grep -E '^[0-9]+(\.[0-9]+){2}(-dev\.[0-9]+)?$' | sed 's/-dev/~dev/' | sort -V | tail -1 | sed 's/~/-/')
        if [[ ! -n "$last_version" ]]; then
            ui_bad "GitHub does not say which version is the newest. Try again in a while."
            exit 1
        fi
    elif [ $# == 0 ]; then
        last_version=$(curl -Ls "https://api.github.com/repos/SandBaad/Shabah/releases/latest" | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/')
        if [[ ! -n "$last_version" ]]; then
            ui_bad "GitHub does not say which version is the newest. Try again in a while."
            exit 1
        fi
    else
        last_version=$1
    fi
    if ! [[ "$last_version" =~ ^v?[0-9]+(\.[0-9]+){1,3}(-dev\.[0-9]+)?$ ]]; then
        ui_bad "Not a version: ${last_version}"; exit 1
    fi
    local before=''
    [[ -x ${BIN} ]] && before=$(timeout 5 ${BIN} -v 2>/dev/null | tail -1 | tr -d '[:space:]')
    ui_fetch "Downloading Shabah ${last_version}" "https://github.com/SandBaad/Shabah/releases/download/${last_version}/x-ui-linux-${arch}.tar.gz" ${tmp}/shabah.tar.gz
    if [[ $? -ne 0 ]] || ! is_whole ${tmp}/shabah.tar.gz "https://github.com/SandBaad/Shabah/releases/download/${last_version}/x-ui-linux-${arch}.tar.gz.sha256" "${last_version}" || ! ui_run "Unpacking" tar -xzf ${tmp}/shabah.tar.gz -C ${tmp}; then
        ui_note "This server must be able to reach github.com"
        rm -rf ${tmp}; exit 1
    fi
    [[ -f ${tmp}/x-ui/x-ui && -d ${tmp}/x-ui/bin ]] || { ui_bad "The downloaded file is incomplete"; rm -rf ${tmp}; exit 1; }

    # only now that the new version is safely on disk, touch the old install
    move_old_shabah
    [[ -f ${DATA_DIR}/x-ui.db ]] || FRESH=1
    if [[ -e ${INSTALL_DIR}/ ]]; then
        ui_run "Stopping ${before:-the old version}" systemctl stop shabah
        mv ${INSTALL_DIR} ${BACKUP_DIR}
        for f in x-ui.db x-ui.db-journal x-ui.db-wal; do
            [[ -f ${DATA_DIR}/$f ]] && cp -f ${DATA_DIR}/$f ${BACKUP_DIR}/ && chmod 600 ${BACKUP_DIR}/$f
        done
        [[ -f ${UNIT} ]] && cp -f ${UNIT} ${BACKUP_DIR}/was.service
        [[ -f ${CMD} ]] && cp -f ${CMD} ${BACKUP_DIR}/was.cmd
    fi
    mkdir -p ${DATA_DIR} && chmod 700 ${DATA_DIR}
    mv ${tmp}/x-ui ${INSTALL_DIR}
    rm -rf ${tmp}
    mv ${INSTALL_DIR}/x-ui ${BIN}

    # the panel looks for the name Go has for all of them
    if [[ ${arch} == armv[567] ]]; then
        mv ${INSTALL_DIR}/bin/xray-linux-${arch} ${INSTALL_DIR}/bin/xray-linux-arm
        chmod +x ${INSTALL_DIR}/bin/xray-linux-arm
    fi
    chmod +x ${BIN} ${INSTALL_DIR}/bin/xray-linux-* ${INSTALL_DIR}/x-ui.sh
    cp -f ${INSTALL_DIR}/shabah.service ${UNIT}
    # the management script ships inside the release archive
    cp -f ${INSTALL_DIR}/x-ui.sh ${CMD}
    chmod +x ${CMD}
    # the command is only "shabah"; remove our old "x-ui" shortcut, never another panel's
    if [[ -L /usr/bin/x-ui && "$(readlink -f /usr/bin/x-ui)" == "/usr/bin/shabah" ]]; then
        rm -f /usr/bin/x-ui
    fi

    config_after_install
    choose_access

    systemctl daemon-reload
    systemctl enable shabah >/dev/null 2>&1
    local ok=0
    ui_run "Starting Shabah ${last_version}" start_and_wait && ok=1
    if [[ $ok == 0 ]]; then
        if [[ -d ${BACKUP_DIR} ]]; then restore_backup; else ui_note "See what happened: shabah log"; fi
        exit 1
    fi
    rm -rf ${BACKUP_DIR}

    if [[ -n "$before" && "$before" != "${last_version#v}" ]]; then
        ui_good "${bold}Updated${plain}  ${before} ${ui_to} ${last_version#v}"
    else
        ui_good "${bold}Shabah ${last_version#v} is running${plain}"
    fi
    show_card
    echo
    if [[ $FRESH == 1 && "$ACCESS" == "private" ]]; then
        /usr/bin/shabah access private
    elif [[ $FRESH == 1 && "$ACCESS" == "domain" ]]; then
        /usr/bin/shabah access domain
    else
        printf '  %sYour panel%s\n\n' "$bold" "$plain"
        ${BIN} uri 2>/dev/null | while read -r l; do [[ -n "$l" ]] && printf '  %s%s%s %s\n' "$dim" "$ui_edge" "$plain" "$l"; done
    fi
    echo
    printf '  %sEverything else: type %s%sshabah%s\n' "$dim" "$plain" "$bold" "$plain"
}

# Arguments: [version] [--join [code]]
# Without a code after --join, the code is asked for (so it stays out of shell history).
JOIN=0
JOIN_CODE=""
ARGS=()
while [[ $# -gt 0 ]]; do
    case "$1" in
        --join)
            JOIN=1
            if [[ -n "$2" && "$2" != --* && "$2" == SHJ* ]]; then JOIN_CODE="$2"; shift; fi
            shift ;;
        *) ARGS+=("$1"); shift ;;
    esac
done
set -- "${ARGS[@]}"

if [[ $JOIN == 1 && -z "$JOIN_CODE" ]]; then
    if [[ ! -t 0 ]]; then
        ui_bad "--join needs the code: run this in a terminal, or pass it after --join"; exit 2
    fi
    read -rp "  ${ui_ask} Paste the join code from the main panel: " JOIN_CODE
    JOIN_CODE=$(echo "$JOIN_CODE" | tr -d '[:space:]')
    [[ "$JOIN_CODE" == SHJ* ]] || { ui_bad "That does not look like a join code"; exit 2; }
fi

UI_LOG=$(mktemp /tmp/shabah-install.XXXXXX)
trap 'rm -f "$UI_LOG"' EXIT
ui_logo "${dim}Shabah for ${release} ${VERSION_ID}${plain}" "${dim}$(arch)${plain}"
note_other_panels
if ! ui_run "Preparing this server" install_dependencies; then
    ui_note "Some packages could not be installed. The last lines were:"
    tail -5 "$UI_LOG" | sed 's/^/    /'
fi
install_shabah $1

if [[ $FRESH == 1 && $JOIN == 0 && "${XUI_NONINTERACTIVE}" != "1" && -t 0 ]]; then
    echo
    read -rp "  ${ui_ask} Close all ports nobody uses, with the smart firewall? ${dim}[y/N]${plain} " fw
    if [[ "$fw" == "y" || "$fw" == "Y" ]]; then
        /usr/bin/shabah firewall
    else
        printf '  %sLater: shabah firewall%s\n' "$dim" "$plain"
    fi
fi

if [[ $JOIN == 1 ]]; then
    echo
    printf '  %sJoining the server network%s\n' "$bold" "$plain"
    if printf '%s\n' "$JOIN_CODE" | ${BIN} node join -; then
        systemctl restart shabah || exit 1
        ui_good "This server is part of the network now"
    else
        ui_bad "Joining failed. Try again with: shabah node join"
        exit 1
    fi
fi
echo
