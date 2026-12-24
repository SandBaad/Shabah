#!/bin/bash

red='\033[0;31m'
green='\033[0;32m'
yellow='\033[0;33m'
plain='\033[0m'

cur_dir=$(pwd)

# check root
[[ $EUID -ne 0 ]] && echo -e "${red}Fatal error: ${plain} Please run this script with root privilege \n " && exit 1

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
echo "The OS release is: $release"

arch() {
    case "$(uname -m)" in
    x86_64 | x64 | amd64) echo 'amd64' ;;
    i*86 | x86) echo '386' ;;
    armv8* | armv8 | arm64 | aarch64) echo 'arm64' ;;
    armv7* | armv7 | arm) echo 'armv7' ;;
    armv6* | armv6) echo 'armv6' ;;
    armv5* | armv5) echo 'armv5' ;;
    s390x) echo 's390x' ;;
    *) echo -e "${green}Unsupported CPU architecture! ${plain}" && rm -f install.sh && exit 1 ;;
    esac
}

echo "arch: $(arch)"

install_dependencies() {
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
    local random_string=$(LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | fold -w "$length" | head -n 1)
    echo "$random_string"
}

# Shabah lives in its own places, so it can sit next to 3x-ui or another x-ui
INSTALL_DIR=/usr/local/shabah
DATA_DIR=/etc/shabah
BACKUP_DIR=/usr/local/shabah-backup
BIN=${INSTALL_DIR}/shabah
UNIT=/etc/systemd/system/shabah.service
FRESH=0

is_old_shabah() {
    [[ -d /usr/local/x-ui ]] && grep -qs "SandBaad/Shabah" /usr/local/x-ui/x-ui.sh /usr/bin/x-ui
}

# Shabah 1.3.0 and older installed itself as "x-ui". Move it to its own name once.
move_old_shabah() {
    is_old_shabah || return 0
    if [[ -d ${INSTALL_DIR} ]]; then
        echo -e "${yellow}Both an old (x-ui) and a new (shabah) Shabah exist; keeping the new one.${plain}"
        return 0
    fi
    echo -e "${green}Moving Shabah from the shared x-ui name to its own name (shabah)...${plain}"
    systemctl stop x-ui 2>/dev/null
    systemctl disable x-ui 2>/dev/null
    rm -f /etc/systemd/system/x-ui.service
    systemctl daemon-reload
    if [[ -f /etc/x-ui/x-ui.db && ! -f ${DATA_DIR}/x-ui.db ]]; then
        mkdir -p ${DATA_DIR}
        cp -a /etc/x-ui/. ${DATA_DIR}/ || { echo -e "${red}Could not copy /etc/x-ui${plain}"; exit 1; }
        mv /etc/x-ui /etc/x-ui.moved-to-shabah
    fi
    mv /usr/local/x-ui ${INSTALL_DIR}
    [[ -f ${INSTALL_DIR}/x-ui && ! -f ${BIN} ]] && mv ${INSTALL_DIR}/x-ui ${BIN}
    grep -qs "SandBaad/Shabah" /usr/bin/x-ui && rm -f /usr/bin/x-ui
    echo -e "${green}Done. From now on the command is: shabah${plain}"
}

note_other_panels() {
    if [[ -d /usr/local/x-ui || -f /etc/systemd/system/x-ui.service ]] && ! is_old_shabah; then
        echo -e "${yellow}Another x-ui/3x-ui panel is installed here. Shabah installs next to it and does not touch it.${plain}"
        echo -e "${yellow}Make sure the two panels do not use the same inbound ports.${plain}"
    fi
}

config_after_install() {
    local existing_username=$(${BIN} setting -show true | grep -Eo 'username: .+' | awk '{print $2}')
    local existing_password=$(${BIN} setting -show true | grep -Eo 'password: .+' | awk '{print $2}')
    local existing_webBasePath=$(${BIN} setting -show true | grep -Eo 'webBasePath: .+' | awk '{print $2}')

    if [[ ${#existing_webBasePath} -lt 4 ]]; then
        if [[ "$existing_username" == "admin" && "$existing_password" == "admin" ]]; then
            local config_webBasePath="${XUI_WEB_BASE_PATH:-$(gen_random_string 15)}"
            local config_username="${XUI_USERNAME:-$(gen_random_string 10)}"
            local config_password="${XUI_PASSWORD:-$(gen_random_string 10)}"
            local config_port="${XUI_PANEL_PORT}"

            if [[ -n "${config_port}" ]]; then
                echo -e "${yellow}Your Panel Port is: ${config_port}${plain}"
            elif [[ "${XUI_NONINTERACTIVE}" != "1" ]] && read -p "Would you like to customize the Panel Port settings? (If not, random port will be applied) [y/n]: " config_confirm \
                && [[ "${config_confirm}" == "y" || "${config_confirm}" == "Y" ]]; then
                read -p "Please set up the panel port: " config_port
                echo -e "${yellow}Your Panel Port is: ${config_port}${plain}"
            else
                local config_port=$(shuf -i 20000-62000 -n 1)
                echo -e "${yellow}Generated random port: ${config_port}${plain}"
            fi

            ${BIN} setting -username "${config_username}" -password "${config_password}" -port "${config_port}" -webBasePath "${config_webBasePath}"
            # 2096 is the default of every x-ui flavour; pick our own
            ${BIN} setting -subPort "$(shuf -i 20000-62000 -n 1)" >/dev/null
            echo -e "This is a fresh installation, generating random login info for security concerns:"
            echo -e "###############################################"
            echo -e "${green}Username: ${config_username}${plain}"
            echo -e "${green}Password: ${config_password}${plain}"
            echo -e "${green}Port: ${config_port}${plain}"
            echo -e "${green}WebBasePath: ${config_webBasePath}${plain}"
            echo -e "###############################################"
            echo -e "${yellow}If you forgot your login info, you can type 'shabah settings' to check${plain}"
        else
            local config_webBasePath=$(gen_random_string 15)
            echo -e "${yellow}WebBasePath is missing or too short. Generating a new one...${plain}"
            ${BIN} setting -webBasePath "${config_webBasePath}"
            echo -e "${green}New WebBasePath: ${config_webBasePath}${plain}"
        fi
    else
        if [[ "$existing_username" == "admin" && "$existing_password" == "admin" ]]; then
            local config_username=$(gen_random_string 10)
            local config_password=$(gen_random_string 10)

            echo -e "${yellow}Default credentials detected. Security update required...${plain}"
            ${BIN} setting -username "${config_username}" -password "${config_password}"
            echo -e "Generated new random login credentials:"
            echo -e "###############################################"
            echo -e "${green}Username: ${config_username}${plain}"
            echo -e "${green}Password: ${config_password}${plain}"
            echo -e "###############################################"
            echo -e "${yellow}If you forgot your login info, you can type 'shabah settings' to check${plain}"
        else
            echo -e "${green}Username, Password, and WebBasePath are properly set.${plain}"
        fi
    fi

    ${BIN} migrate
}

# Fresh installs choose how the panel is reached before it starts for the first time,
# so it is never public by accident. Updates keep the previous choice.
ACCESS=""
choose_access() {
    [[ $FRESH == 1 ]] || return 0
    ACCESS="${XUI_ACCESS:-}"
    if [[ -z "$ACCESS" && "${XUI_NONINTERACTIVE}" != "1" && -t 0 ]]; then
        echo
        echo -e "How should the panel be reached? (change it later with: ${green}shabah access${plain})"
        echo -e "  1) Hidden, SSH tunnel only (recommended)"
        echo -e "  2) HTTPS domain"
        echo -e "  3) Public on the server IP"
        read -p "Choose [1]: " acc
        case "$acc" in
            2) ACCESS=domain ;;
            3) ACCESS=public ;;
            *) ACCESS=private ;;
        esac
    fi
    [[ -z "$ACCESS" ]] && ACCESS=private
    if [[ "$ACCESS" != "public" ]]; then
        ${BIN} setting -listenIP 127.0.0.1 >/dev/null
    fi
}

restore_backup() {
    echo -e "${red}The new version did not start. Putting the previous version back...${plain}"
    systemctl stop shabah 2>/dev/null
    rm -rf ${INSTALL_DIR}
    mv ${BACKUP_DIR} ${INSTALL_DIR}
    [[ -f ${INSTALL_DIR}/x-ui.db ]] && mv -f ${INSTALL_DIR}/x-ui.db ${DATA_DIR}/x-ui.db
    systemctl start shabah
}

install_shabah() {
    if [[ -e ${BACKUP_DIR}/ ]]; then
        if [[ "${XUI_NONINTERACTIVE}" == "1" ]]; then
            restore_confirm="n"
        else
            read -p "Failed installation detected. Do you want to restore previously installed version? [y/n]? ": restore_confirm
        fi
        if [[ "${restore_confirm}" == "y" || "${restore_confirm}" == "Y" ]]; then
            restore_backup
            echo -e "${green}Previous version restored, it is up and running now...${plain}"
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
            echo -e "${red}Failed to fetch the Shabah version, it maybe due to Github API restrictions, please try it later${plain}"
            exit 1
        fi
        echo -e "Got Shabah test version: ${last_version}, beginning the installation..."
    elif [ $# == 0 ]; then
        last_version=$(curl -Ls "https://api.github.com/repos/SandBaad/Shabah/releases/latest" | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/')
        if [[ ! -n "$last_version" ]]; then
            echo -e "${red}Failed to fetch the Shabah version, it maybe due to Github API restrictions, please try it later${plain}"
            exit 1
        fi
        echo -e "Got Shabah latest version: ${last_version}, beginning the installation..."
    else
        last_version=$1
        echo -e "Beginning to install Shabah ${last_version}"
    fi
    if ! [[ "$last_version" =~ ^v?[0-9]+(\.[0-9]+){1,3}(-dev\.[0-9]+)?$ ]]; then
        echo -e "${red}Invalid version: ${last_version}${plain}"; exit 1
    fi
    wget -q --show-progress -O ${tmp}/shabah.tar.gz "https://github.com/SandBaad/Shabah/releases/download/${last_version}/x-ui-linux-${arch}.tar.gz"
    if [[ $? -ne 0 ]] || ! tar -xzf ${tmp}/shabah.tar.gz -C ${tmp}; then
        echo -e "${red}Downloading Shabah ${last_version} failed, please be sure that your server can access Github${plain}"
        rm -rf ${tmp}; exit 1
    fi
    [[ -f ${tmp}/x-ui/x-ui && -d ${tmp}/x-ui/bin ]] || { echo -e "${red}The downloaded archive is incomplete${plain}"; rm -rf ${tmp}; exit 1; }

    # only now that the new version is safely on disk, touch the old install
    move_old_shabah
    [[ -f ${DATA_DIR}/x-ui.db ]] || FRESH=1
    if [[ -e ${INSTALL_DIR}/ ]]; then
        systemctl stop shabah 2>/dev/null
        mv ${INSTALL_DIR} ${BACKUP_DIR}
        [[ -f ${DATA_DIR}/x-ui.db ]] && cp -f ${DATA_DIR}/x-ui.db ${BACKUP_DIR}/
    fi
    mkdir -p ${DATA_DIR}
    mv ${tmp}/x-ui ${INSTALL_DIR}
    rm -rf ${tmp}
    mv ${INSTALL_DIR}/x-ui ${BIN}

    if [[ ${arch} == "armv7" ]]; then
        mv ${INSTALL_DIR}/bin/xray-linux-${arch} ${INSTALL_DIR}/bin/xray-linux-arm
        chmod +x ${INSTALL_DIR}/bin/xray-linux-arm
    fi
    chmod +x ${BIN} ${INSTALL_DIR}/bin/xray-linux-* ${INSTALL_DIR}/x-ui.sh
    cp -f ${INSTALL_DIR}/shabah.service ${UNIT}
    # the management script ships inside the release archive
    cp -f ${INSTALL_DIR}/x-ui.sh /usr/bin/shabah
    chmod +x /usr/bin/shabah
    # the command is only "shabah"; remove our old "x-ui" shortcut, never another panel's
    if [[ -L /usr/bin/x-ui && "$(readlink -f /usr/bin/x-ui)" == "/usr/bin/shabah" ]]; then
        rm -f /usr/bin/x-ui
    fi

    config_after_install
    choose_access

    systemctl daemon-reload
    systemctl enable shabah >/dev/null 2>&1
    systemctl start shabah
    local ok=0
    for i in $(seq 1 15); do
        sleep 1
        if systemctl is-active --quiet shabah; then ok=1; break; fi
    done
    if [[ $ok == 0 ]]; then
        if [[ -d ${BACKUP_DIR} ]]; then restore_backup; else echo -e "${red}Shabah did not start. Check: shabah log${plain}"; fi
        exit 1
    fi
    rm -rf ${BACKUP_DIR}

    echo -e "${green}Shabah ${last_version}${plain} installation finished, it is up and running now..."
    echo -e ""
    if [[ $FRESH == 1 && "$ACCESS" == "private" ]]; then
        /usr/bin/shabah access private
    elif [[ $FRESH == 1 && "$ACCESS" == "domain" ]]; then
        /usr/bin/shabah access domain
    else
        echo -e "You may access the Panel with following URL(s):${yellow}"
        ${BIN} uri
        echo -e "${plain}"
    fi
    echo "Shabah Control Menu Usage"
    echo "------------------------------------------"
    echo "shabah              - Admin Management Script"
    echo "shabah start|stop|restart|status|log"
    echo "shabah settings     - Current Settings"
    echo "shabah update       - Update"
    echo "shabah uninstall    - Uninstall"
    echo "shabah firewall     - Smart firewall (close unused ports)"
    echo "shabah access       - Hide the panel, use a domain, or make it public"
    echo "shabah node         - Join a server network: node join | status | leave"
    echo "shabah help         - All commands"
    echo "------------------------------------------"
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
        echo -e "${red}--join needs the code: run this in a terminal, or pass it after --join${plain}"; exit 2
    fi
    read -r -p "Paste the join code from the main panel: " JOIN_CODE
    JOIN_CODE=$(echo "$JOIN_CODE" | tr -d '[:space:]')
    [[ "$JOIN_CODE" == SHJ* ]] || { echo -e "${red}That does not look like a join code.${plain}"; exit 2; }
fi

echo -e "${green}Running...${plain}"
install_dependencies
note_other_panels
install_shabah $1

if [[ $FRESH == 1 && $JOIN == 0 && "${XUI_NONINTERACTIVE}" != "1" && -t 0 ]]; then
    echo
    read -p "Set up the smart firewall now? It keeps only the ports in use and blocks the rest [y/N]: " fw
    if [[ "$fw" == "y" || "$fw" == "Y" ]]; then
        /usr/bin/shabah firewall
    else
        echo -e "You can do it later with: ${green}shabah firewall${plain}"
    fi
fi

if [[ $JOIN == 1 ]]; then
    echo
    echo -e "${green}Joining the server network...${plain}"
    if printf '%s\n' "$JOIN_CODE" | ${BIN} node join -; then
        systemctl restart shabah || exit 1
        echo -e "${green}This server is now part of the network.${plain}"
    else
        echo -e "${red}Joining failed. You can retry later with: shabah node join${plain}"
        exit 1
    fi
fi
