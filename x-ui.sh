#!/bin/bash

red='\033[0;31m'
green='\033[0;32m'
yellow='\033[0;33m'
plain='\033[0m'

#Add some basic function here
function LOGD() {
    echo -e "${yellow}[DEG] $* ${plain}"
}

function LOGE() {
    echo -e "${red}[ERR] $* ${plain}"
}

function LOGI() {
    echo -e "${green}[INF] $* ${plain}"
}
# check root
[[ $EUID -ne 0 ]] && LOGE "ERROR: You must be root to run this script! \n" && exit 1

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

confirm() {
    if [[ $# > 1 ]]; then
        echo && read -p "$1 [Default $2]: " temp
        if [[ x"${temp}" == x"" ]]; then
            temp=$2
        fi
    else
        read -p "$1 [y/n]: " temp
    fi
    if [[ x"${temp}" == x"y" || x"${temp}" == x"Y" ]]; then
        return 0
    else
        return 1
    fi
}

confirm_restart() {
    confirm "Restart the panel, Attention: Restarting the panel will also restart xray" "y"
    if [[ $? == 0 ]]; then
        restart
    else
        show_menu
    fi
}

before_show_menu() {
    echo && echo -n -e "${yellow}Press enter to return to the main menu: ${plain}" && read temp
    show_menu
}

install() {
    bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)
    if [[ $? == 0 ]]; then
        if [[ $# == 0 ]]; then
            start
        else
            start 0
        fi
    fi
}

update() {
    confirm "This function will forcefully reinstall the latest version, and the data will not be lost. Do you want to continue?" "n"
    if [[ $? != 0 ]]; then
        LOGE "Cancelled"
        if [[ $# == 0 ]]; then
            before_show_menu
        fi
        return 0
    fi
    # a panel on a test version stays with the test versions, never goes back
    local channel=""
    [[ "$(/usr/local/x-ui/shabah -v 2>/dev/null || /usr/local/shabah/shabah -v 2>/dev/null)" == *-dev.* ]] && channel="dev"
    bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh) $channel
    if [[ $? == 0 ]]; then
        LOGI "Update is complete, Panel has automatically restarted "
        exit 0
    fi
}

legacy_version() {
    echo "Enter the panel version (like 1.6.0):"
    read panel_version

    if [ -z "$panel_version" ]; then
        echo "Panel version cannot be empty. Exiting."
        exit 1
    fi

    download_link="https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh"

    # Use the entered panel version in the download link
    install_command="bash <(curl -Ls $download_link) $panel_version"

    echo "Downloading and installing panel version $panel_version..."
    eval $install_command
}

# Function to handle the deletion of the script file
delete_script() {
    rm "$0" # Remove the script file itself
    exit 1
}

uninstall() {
    confirm "Are you sure you want to uninstall the panel? xray will also uninstalled!" " n"
    if [[ $? != 0 ]]; then
        if [[ $# == 0 ]]; then
            show_menu
        fi
        return 0
    fi
    systemctl stop shabah
    systemctl disable shabah
    rm /etc/systemd/system/shabah.service -f
    systemctl daemon-reload
    systemctl reset-failed
    rm /etc/shabah/ -rf
    rm /usr/local/shabah/ -rf
    if [[ -L /usr/bin/x-ui && "$(readlink -f /usr/bin/x-ui)" == "/usr/bin/shabah" ]]; then
        rm -f /usr/bin/x-ui
    fi
    rm -f /usr/bin/shabah
    echo -e "\nUninstalled Successfully."
    echo ""
    echo -e "If you need to install this panel again, you can use below command:"
    echo -e "${green}bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)${plain}"
    echo ""
    # Trap the SIGTERM signal
    trap delete_script SIGTERM
    delete_script
}

reset_user() {
    confirm "Are you sure to reset the username and password of the panel?" "n"
    if [[ $? != 0 ]]; then
        if [[ $# == 0 ]]; then
            show_menu
        fi
        return 0
    fi

    read -rp "Please set the login username [default is a random username]: " config_account
    [[ -z $config_account ]] && config_account=$(gen_random_string 10)
    read -rp "Please set the login password [default is a random password]: " config_password
    [[ -z $config_password ]] && config_password=$(gen_random_string 18)
    /usr/local/shabah/shabah setting -username "${config_account}" -password "${config_password}"
    
    echo -e "Panel login username has been reset to: ${green} ${config_account} ${plain}"
    echo -e "Panel login password has been reset to: ${green} ${config_password} ${plain}"
    echo -e "${green} Please use the new login username and password to access the Shabah panel. Also remember them! ${plain}"
    confirm "Also turn off two-step verification (use this if you lost your authenticator app)?" "n"
    if [[ $? == 0 ]]; then
        /usr/local/shabah/shabah setting -resetTwoFactor
    fi

    confirm_restart
}

gen_random_string() {
    local length="$1"
    local random_string=$(LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | fold -w "$length" | head -n 1)
    echo "$random_string"
}

reset_webbasepath() {
    echo -e "${yellow}Resetting Web Base Path${plain}"

    read -rp "Are you sure you want to reset the web base path? (y/n): " confirm
    if [[ $confirm != "y" && $confirm != "Y" ]]; then
        echo -e "${yellow}Operation canceled.${plain}"
        return
    fi

    config_webBasePath=$(gen_random_string 10)

    # Apply the new web base path setting
    /usr/local/shabah/shabah setting -webBasePath "${config_webBasePath}" >/dev/null 2>&1

    echo -e "Web base path has been reset to: ${green}${config_webBasePath}${plain}"
    echo -e "${green}Please use the new web base path to access the panel.${plain}"
    restart
}

reset_config() {
    confirm "Are you sure you want to reset all panel settings? Account data will not be lost, Username and password will not change" "n"
    if [[ $? != 0 ]]; then
        if [[ $# == 0 ]]; then
            show_menu
        fi
        return 0
    fi
    /usr/local/shabah/shabah setting -reset
    echo -e "All panel settings have been reset to default. Please restart the panel now, and use the default ${green}54321${plain} Port to Access the web Panel"
    confirm_restart
}

check_config() {
    info=$(/usr/local/shabah/shabah setting -show true)
    if [[ $? != 0 ]]; then
        LOGE "Get current settings error, please check logs"
        show_menu
    fi
    LOGI "${info}"
}

get_uri() {
    info=$(/usr/local/shabah/shabah uri)
    if [[ $? != 0 ]]; then
        LOGE "Get current uri error"
        show_menu
    fi
    LOGI "You may access the Panel with following URL(s):"
    echo -e "${yellow}${info}${plain}"
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

set_port() {
    echo && echo -n -e "Enter port number[1-65535]: " && read port
    if [[ -z "${port}" ]]; then
        LOGD "Cancelled"
        before_show_menu
    else
        /usr/local/shabah/shabah setting -port ${port}
        echo -e "The port is set, Please restart the panel now, and use the new port ${green}${port}${plain} to access web panel"
        confirm_restart
    fi
}

start() {
    check_status
    if [[ $? == 0 ]]; then
        echo ""
        LOGI "Panel is running, No need to start again, If you need to restart, please select restart"
    else
        systemctl start shabah
        sleep 2
        check_status
        if [[ $? == 0 ]]; then
            LOGI "Shabah Started Successfully"
        else
            LOGE "panel Failed to start, Probably because it takes longer than two seconds to start, Please check the log information later"
        fi
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

stop() {
    check_status
    if [[ $? == 1 ]]; then
        echo ""
        LOGI "Panel stopped, No need to stop again!"
    else
        systemctl stop shabah
        sleep 2
        check_status
        if [[ $? == 1 ]]; then
            LOGI "Shabah and xray stopped successfully"
        else
            LOGE "Panel stop failed, Probably because the stop time exceeds two seconds, Please check the log information later"
        fi
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

restart() {
    systemctl restart shabah
    sleep 2
    check_status
    if [[ $? == 0 ]]; then
        LOGI "Shabah and xray Restarted successfully"
    else
        LOGE "Panel restart failed, Probably because it takes longer than two seconds to start, Please check the log information later"
    fi
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

restart_xray() {
    systemctl reload shabah
    LOGI "xray-core Restart signal sent successfully, Please check the log information to confirm whether xray restarted successfully"
    sleep 2
    show_xray_status
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

status() {
    systemctl status shabah -l
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

enable() {
    systemctl enable shabah
    if [[ $? == 0 ]]; then
        LOGI "Shabah Set to boot automatically on startup successfully"
    else
        LOGE "Shabah Failed to set Autostart"
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

disable() {
    systemctl disable shabah
    if [[ $? == 0 ]]; then
        LOGI "Shabah Autostart Cancelled successfully"
    else
        LOGE "Shabah Failed to cancel autostart"
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

show_log() {
    echo -e "${green}\t1.${plain} Debug Log"
    echo -e "${green}\t2.${plain} Clear All logs"
    echo -e "${green}\t0.${plain} Back to Main Menu"
    read -p "Choose an option: " choice

    case "$choice" in
    0)
        return
        ;;
    1)
        journalctl -u shabah -e --no-pager -f -p debug
        if [[ $# == 0 ]]; then
        before_show_menu
        fi
        ;;
    2)
        sudo journalctl --rotate
        sudo journalctl --vacuum-time=1s
        echo "All Logs cleared."
        restart
        ;;
    *)
        echo "Invalid choice"
        ;;
    esac
}

update_shell() {
    wget -O /usr/bin/shabah -N --no-check-certificate https://github.com/SandBaad/Shabah/raw/main/x-ui.sh
    if [[ $? != 0 ]]; then
        echo ""
        LOGE "Failed to download script, Please check whether the machine can connect Github"
        before_show_menu
    else
        chmod +x /usr/bin/shabah
        LOGI "Upgrade script succeeded, Please rerun the script" && exit 0
    fi
}

# 0: running, 1: not running, 2: not installed
check_status() {
    if [[ ! -f /etc/systemd/system/shabah.service ]]; then
        return 2
    fi
    # not "systemctl status": that one searches the logs, which takes a minute where they are big
    if systemctl is-active --quiet shabah; then
        return 0
    else
        return 1
    fi
}

check_enabled() {
    temp=$(systemctl is-enabled shabah)
    if [[ x"${temp}" == x"enabled" ]]; then
        return 0
    else
        return 1
    fi
}

check_uninstall() {
    check_status
    if [[ $? != 2 ]]; then
        echo ""
        LOGE "Panel installed, Please do not reinstall"
        if [[ $# == 0 ]]; then
            before_show_menu
        fi
        return 1
    else
        return 0
    fi
}

check_install() {
    check_status
    if [[ $? == 2 ]]; then
        echo ""
        LOGE "Please install the panel first"
        if [[ $# == 0 ]]; then
            before_show_menu
        fi
        return 1
    else
        return 0
    fi
}

show_status() {
    check_status
    case $? in
    0)
        echo -e "Panel state: ${green}Running${plain}"
        show_enable_status
        ;;
    1)
        echo -e "Panel state: ${yellow}Not Running${plain}"
        show_enable_status
        ;;
    2)
        echo -e "Panel state: ${red}Not Installed${plain}"
        ;;
    esac
    show_xray_status
}

show_enable_status() {
    check_enabled
    if [[ $? == 0 ]]; then
        echo -e "Start automatically: ${green}Yes${plain}"
    else
        echo -e "Start automatically: ${red}No${plain}"
    fi
}

check_xray_status() {
    count=$(ps -ef | grep "xray-linux" | grep -v "grep" | wc -l)
    if [[ count -ne 0 ]]; then
        return 0
    else
        return 1
    fi
}

show_xray_status() {
    check_xray_status
    if [[ $? == 0 ]]; then
        echo -e "xray state: ${green}Running${plain}"
    else
        echo -e "xray state: ${red}Not Running${plain}"
    fi
}

install_acme() {
    # Check if acme.sh is already installed
    if command -v ~/.acme.sh/acme.sh &>/dev/null; then
        LOGI "acme.sh is already installed."
        return 0
    fi

    LOGI "Installing acme.sh..."
    cd ~ || return 1 # Ensure you can change to the home directory

    curl -s https://get.acme.sh | sh
    if [ $? -ne 0 ]; then
        LOGE "Installation of acme.sh failed."
        return 1
    else
        LOGI "Installation of acme.sh succeeded."
    fi

    return 0
}

ssl_cert_issue_main() {
    echo -e "${green}\t1.${plain} Get SSL"
    echo -e "${green}\t2.${plain} Revoke"
    echo -e "${green}\t3.${plain} Force Renew"
    echo -e "${green}\t4.${plain} Show Existing Domains"
    echo -e "${green}\t5.${plain} Set Cert paths for the panel"
    echo -e "${green}\t0.${plain} Back to Main Menu"

    read -p "Choose an option: " choice
    case "$choice" in
    0)
        show_menu
        ;;
    1)
        ssl_cert_issue
        ;;
    2)
        local domains=$(find /root/cert/ -mindepth 1 -maxdepth 1 -type d -exec basename {} \;)
        if [ -z "$domains" ]; then
            echo "No certificates found to revoke."
        else
            echo "Existing domains:"
            echo "$domains"
            read -p "Please enter a domain from the list to revoke the certificate: " domain
            if echo "$domains" | grep -qw "$domain"; then
                ~/.acme.sh/acme.sh --revoke -d ${domain}
                LOGI "Certificate revoked for domain: $domain"
            else
                echo "Invalid domain entered."
            fi
        fi
        ;;
    3)
        local domains=$(find /root/cert/ -mindepth 1 -maxdepth 1 -type d -exec basename {} \;)
        if [ -z "$domains" ]; then
            echo "No certificates found to renew."
        else
            echo "Existing domains:"
            echo "$domains"
            read -p "Please enter a domain from the list to renew the SSL certificate: " domain
            if echo "$domains" | grep -qw "$domain"; then
                ~/.acme.sh/acme.sh --renew -d ${domain} --force
                LOGI "Certificate forcefully renewed for domain: $domain"
            else
                echo "Invalid domain entered."
            fi
        fi
        ;;
    4)
        local domains=$(find /root/cert/ -mindepth 1 -maxdepth 1 -type d -exec basename {} \;)
        if [ -z "$domains" ]; then
            echo "No certificates found."
        else
            echo "Existing domains and their paths:"
            for domain in $domains; do
                local cert_path="/root/cert/${domain}/fullchain.pem"
                local key_path="/root/cert/${domain}/privkey.pem"
                if [[ -f "${cert_path}" && -f "${key_path}" ]]; then
                    echo -e "Domain: ${domain}"
                    echo -e "\tCertificate Path: ${cert_path}"
                    echo -e "\tPrivate Key Path: ${key_path}"
                else
                    echo -e "Domain: ${domain} - Certificate or Key missing."
                fi
            done
        fi
        ;;
    5)
        local domains=$(find /root/cert/ -mindepth 1 -maxdepth 1 -type d -exec basename {} \;)
        if [ -z "$domains" ]; then
            echo "No certificates found."
        else
            echo "Available domains:"
            echo "$domains"
            read -p "Please choose a domain to set the panel paths: " domain

            if echo "$domains" | grep -qw "$domain"; then
                local webCertFile="/root/cert/${domain}/fullchain.pem"
                local webKeyFile="/root/cert/${domain}/privkey.pem"

                if [[ -f "${webCertFile}" && -f "${webKeyFile}" ]]; then
                    /usr/local/shabah/shabah cert -webCert "$webCertFile" -webCertKey "$webKeyFile"
                    echo "Panel paths set for domain: $domain"
                    echo "  - Certificate File: $webCertFile"
                    echo "  - Private Key File: $webKeyFile"
                    restart
                else
                    echo "Certificate or private key not found for domain: $domain."
                fi
            else
                echo "Invalid domain entered."
            fi
        fi
        ;;

    *)
        echo "Invalid choice"
        ;;
    esac
}

ssl_cert_issue() {
    # check for acme.sh first
    if ! command -v ~/.acme.sh/acme.sh &>/dev/null; then
        echo "acme.sh could not be found. we will install it"
        install_acme
        if [ $? -ne 0 ]; then
            LOGE "install acme failed, please check logs"
            exit 1
        fi
    fi

    # install socat second
    case "${release}" in
    ubuntu | debian | armbian)
        apt update && apt install socat -y
        ;;
    centos | almalinux | rocky | ol)
        yum -y update && yum -y install socat
        ;;
    fedora | amzn)
        dnf -y update && dnf -y install socat
        ;;
    arch | manjaro | parch)
        pacman -Sy --noconfirm socat
        ;;
    *)
        echo -e "${red}Unsupported operating system. Please check the script and install the necessary packages manually.${plain}\n"
        exit 1
        ;;
    esac
    if [ $? -ne 0 ]; then
        LOGE "install socat failed, please check logs"
        exit 1
    else
        LOGI "install socat succeed..."
    fi

    # get the domain here, and we need to verify it
    local domain=""
    read -p "Please enter your domain name: " domain
    LOGD "Your domain is: ${domain}, checking it..."

    # check if there already exists a certificate
    local currentCert=$(~/.acme.sh/acme.sh --list | tail -1 | awk '{print $1}')
    if [ "${currentCert}" == "${domain}" ]; then
        local certInfo=$(~/.acme.sh/acme.sh --list)
        LOGE "System already has certificates for this domain. Cannot issue again. Current certificate details:"
        LOGI "$certInfo"
        exit 1
    else
        LOGI "Your domain is ready for issuing certificates now..."
    fi

    # create a directory for the certificate
    certPath="/root/cert/${domain}"
    if [ ! -d "$certPath" ]; then
        mkdir -p "$certPath"
    else
        rm -rf "$certPath"
        mkdir -p "$certPath"
    fi

    # get the port number for the standalone server
    local WebPort=80
    read -p "Please choose which port to use (default is 80): " WebPort
    if [[ ${WebPort} -gt 65535 || ${WebPort} -lt 1 ]]; then
        LOGE "Your input ${WebPort} is invalid, will use default port 80."
        WebPort=80
    fi
    LOGI "Will use port: ${WebPort} to issue certificates. Please make sure this port is open."

    # issue the certificate
    ~/.acme.sh/acme.sh --set-default-ca --server letsencrypt
    ~/.acme.sh/acme.sh --issue -d ${domain} --listen-v6 --standalone --httpport ${WebPort}
    if [ $? -ne 0 ]; then
        LOGE "Issuing certificate failed, please check logs."
        rm -rf ~/.acme.sh/${domain}
        exit 1
    else
        LOGE "Issuing certificate succeeded, installing certificates..."
    fi

    # install the certificate
    ~/.acme.sh/acme.sh --installcert -d ${domain} \
        --key-file /root/cert/${domain}/privkey.pem \
        --fullchain-file /root/cert/${domain}/fullchain.pem

    if [ $? -ne 0 ]; then
        LOGE "Installing certificate failed, exiting."
        rm -rf ~/.acme.sh/${domain}
        exit 1
    else
        LOGI "Installing certificate succeeded, enabling auto renew..."
    fi

    # enable auto-renew
    ~/.acme.sh/acme.sh --upgrade --auto-upgrade
    if [ $? -ne 0 ]; then
        LOGE "Auto renew failed, certificate details:"
        ls -lah cert/*
        chmod 755 $certPath/*
        exit 1
    else
        LOGI "Auto renew succeeded, certificate details:"
        ls -lah cert/*
        chmod 755 $certPath/*
    fi

    # Prompt user to set panel paths after successful certificate installation
    read -p "Would you like to set this certificate for the panel? (y/n): " setPanel
    if [[ "$setPanel" == "y" || "$setPanel" == "Y" ]]; then
        local webCertFile="/root/cert/${domain}/fullchain.pem"
        local webKeyFile="/root/cert/${domain}/privkey.pem"

        if [[ -f "$webCertFile" && -f "$webKeyFile" ]]; then
            /usr/local/shabah/shabah cert -webCert "$webCertFile" -webCertKey "$webKeyFile"
            LOGI "Panel paths set for domain: $domain"
            LOGI "  - Certificate File: $webCertFile"
            LOGI "  - Private Key File: $webKeyFile"
            restart
        else
            LOGE "Error: Certificate or private key file not found for domain: $domain."
        fi
    else
        LOGI "Skipping panel path setting."
    fi
}

ssl_cert_issue_CF() {
    echo -E ""
    LOGD "******Instructions for use******"
    LOGI "This Acme script requires the following data:"
    LOGI "1.Cloudflare Registered e-mail"
    LOGI "2.Cloudflare Global API Key"
    LOGI "3.The domain name that has been resolved dns to the current server by Cloudflare"
    LOGI "4.The script applies for a certificate. The default installation path is /root/cert "
    confirm "Confirmed?[y/n]" "y"
    if [ $? -eq 0 ]; then
        # check for acme.sh first
        if ! command -v ~/.acme.sh/acme.sh &>/dev/null; then
            echo "acme.sh could not be found. we will install it"
            install_acme
            if [ $? -ne 0 ]; then
                LOGE "install acme failed, please check logs"
                exit 1
            fi
        fi
        CF_Domain=""
        CF_GlobalKey=""
        CF_AccountEmail=""
        certPath=/root/cert
        if [ ! -d "$certPath" ]; then
            mkdir $certPath
        else
            rm -rf $certPath
            mkdir $certPath
        fi
        LOGD "Please set a domain name:"
        read -p "Input your domain here:" CF_Domain
        LOGD "Your domain name is set to:${CF_Domain}"
        LOGD "Please set the API key:"
        read -p "Input your key here:" CF_GlobalKey
        LOGD "Your API key is:${CF_GlobalKey}"
        LOGD "Please set up registered email:"
        read -p "Input your email here:" CF_AccountEmail
        LOGD "Your registered email address is:${CF_AccountEmail}"
        ~/.acme.sh/acme.sh --set-default-ca --server letsencrypt
        if [ $? -ne 0 ]; then
            LOGE "Default CA, Lets'Encrypt fail, script exiting..."
            exit 1
        fi
        export CF_Key="${CF_GlobalKey}"
        export CF_Email=${CF_AccountEmail}
        ~/.acme.sh/acme.sh --issue --dns dns_cf -d ${CF_Domain} -d *.${CF_Domain} --log
        if [ $? -ne 0 ]; then
            LOGE "Certificate issuance failed, script exiting..."
            exit 1
        else
            LOGI "Certificate issued Successfully, Installing..."
        fi
        ~/.acme.sh/acme.sh --installcert -d ${CF_Domain} -d *.${CF_Domain} --ca-file /root/cert/ca.cer \
            --cert-file /root/cert/${CF_Domain}.cer --key-file /root/cert/${CF_Domain}.key \
            --fullchain-file /root/cert/fullchain.cer
        if [ $? -ne 0 ]; then
            LOGE "Certificate installation failed, script exiting..."
            exit 1
        else
            LOGI "Certificate installed Successfully,Turning on automatic updates..."
        fi
        ~/.acme.sh/acme.sh --upgrade --auto-upgrade
        if [ $? -ne 0 ]; then
            LOGE "Auto update setup Failed, script exiting..."
            ls -lah cert
            chmod 755 $certPath
            exit 1
        else
            LOGI "The certificate is installed and auto-renewal is turned on, Specific information is as follows"
            ls -lah cert
            chmod 755 $certPath
        fi
    else
        show_menu
    fi
}

# ---------- Smart firewall ----------
detect_ssh_ports() {
    local ports=""
    if command -v sshd &>/dev/null; then
        ports=$(sshd -T 2>/dev/null | awk '/^port /{print $2}')
    fi
    [[ -z "$ports" ]] && ports=$(grep -Ei '^\s*Port\s+[0-9]+' /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf 2>/dev/null | awk '{print $NF}')
    # the port of the SSH session running this script
    [[ -n "$SSH_CONNECTION" ]] && ports="$ports $(echo $SSH_CONNECTION | awk '{print $4}')"
    [[ -z "$ports" ]] && ports=22
    echo $ports | tr ' ' '\n' | sort -un | tr '\n' ' '
}

# prints "port/proto process" for every port listening on a public address
detect_public_listeners() {
    ss -Htulnp 2>/dev/null | awk '{
        proto=$1; addr=$5; proc=$7
        n=split(addr, a, ":"); port=a[n]; host=substr(addr, 1, length(addr)-length(port)-1)
        if (host ~ /^(127\.|\[?::1\]?$|localhost)/) next
        gsub(/users:\(\("/, "", proc); gsub(/".*/, "", proc)
        print port "/" proto " " (proc == "" ? "-" : proc)
    }' | sort -u | sort -t/ -k1,1n
}

# Servers that already run tunnels or containers get no host firewall from us:
# a default-deny policy could cut GRE/IPIP/WireGuard or Docker traffic.
other_network_tools() {
    local found=""
    ip -d link show 2>/dev/null | grep -Eq '\b(gre|gretap|ipip|sit|ip6tnl|vxlan|wireguard)\b' && found+=" tunnels"
    command -v docker &>/dev/null && found+=" docker"
    echo "$found"
}

smart_firewall() {
    if ! command -v ufw &>/dev/null; then
        local others=$(other_network_tools)
        if [[ -n "$others" ]]; then
            echo -e "${yellow}ufw is not installed and this server also runs:${others}.${plain}"
            echo -e "${yellow}Shabah will not install a host firewall here, so nothing else gets cut off.${plain}"
            return 0
        fi
        echo -e "${yellow}Installing ufw...${plain}"
        if command -v apt-get &>/dev/null; then apt-get update -qq && apt-get install -y -qq ufw
        elif command -v dnf &>/dev/null; then dnf install -y -q ufw
        elif command -v yum &>/dev/null; then yum install -y -q epel-release && yum install -y -q ufw
        else echo -e "${red}Could not install ufw on this system.${plain}"; return 1; fi
    fi

    local panel_port=$(/usr/local/shabah/shabah setting -show true 2>/dev/null | grep -Eo 'port: [0-9]+' | awk '{print $2}')
    local panel_open=1
    panel_info | grep -qE '^listen: (127\.|::1)' && panel_open=0 # reached through SSH or a web server here

    # ufw already on: someone else owns the policy. Only add Shabah's own ports.
    if ufw status 2>/dev/null | grep -q "Status: active"; then
        echo -e "${green}ufw is already active on this server.${plain} Its policy and other rules stay as they are."
        echo -e "Shabah will open the ports of its inbounds and of the subscription to everybody (rules marked 'shabah')."
        confirm "Let Shabah manage its own ports in ufw?" "y" || return 0
        # a panel nobody reaches from outside stays that way, unless its owner wants it otherwise
        if [[ -n "$panel_port" && $panel_open == 1 ]] && ! ufw status 2>/dev/null | grep -qE "^${panel_port}(/tcp)? +ALLOW +Anywhere"; then
            confirm "The panel's port ${panel_port} is closed for the internet. Open it?" "n" && ufw allow "$panel_port/tcp" comment "shabah: panel" >/dev/null
        fi
        /usr/local/shabah/shabah setting -firewall on >/dev/null
        systemctl restart shabah 2>/dev/null
        echo -e "${green}Done.${plain} Turn it off any time with: ${green}shabah setting -firewall off${plain} (in the menu: firewall)"
        return 0
    fi

    local others=$(other_network_tools)
    if [[ -n "$others" ]]; then
        echo -e "${yellow}This server also runs:${others}.${plain}"
        echo -e "${yellow}Turning on a block-everything firewall here could cut that traffic, so Shabah will not do it.${plain}"
        echo -e "If you manage ufw yourself, turn it on first and run this again: Shabah will then only add its own ports."
        return 0
    fi

    local ssh_ports=$(detect_ssh_ports)
    declare -A keep
    local p
    for p in $ssh_ports; do keep["$p/tcp"]="ssh"; done
    [[ -n "$panel_port" && $panel_open == 1 ]] && keep["$panel_port/tcp"]="Shabah panel"
    while read -r spec proc; do
        [[ -z "$spec" ]] && continue
        [[ -z "${keep[$spec]}" ]] && keep["$spec"]="$proc"
    done < <(detect_public_listeners)

    echo
    echo -e "${green}These ports are in use on this server and will stay open:${plain}"
    for p in $(printf '%s\n' "${!keep[@]}" | sort -t/ -k1,1n); do
        printf "   %-14s %s\n" "$p" "${keep[$p]}"
    done
    echo -e "${yellow}Everything else coming in from the internet will be blocked.${plain}"
    echo -e "Ports of inbounds you create later in the panel are opened automatically."
    echo
    read -p "Extra ports to keep open, e.g. a tunnel port (443,8443 or 2000-2010), or Enter for none: " extra
    if [[ -n "$extra" ]]; then
        if ! [[ $extra =~ ^([0-9]+|[0-9]+-[0-9]+)(,([0-9]+|[0-9]+-[0-9]+))*$ ]]; then
            echo -e "${red}Invalid port list.${plain}"; return 1
        fi
    fi
    confirm "Apply this firewall now?" "y" || return 0

    # no reset: existing rules are kept, ufw is simply off right now
    ufw default deny incoming >/dev/null
    ufw default allow outgoing >/dev/null
    for p in "${!keep[@]}"; do ufw allow "$p" comment "shabah: ${keep[$p]}" >/dev/null; done
    IFS=',' read -ra EXTRA <<<"$extra"
    for p in "${EXTRA[@]}"; do
        [[ -z "$p" ]] && continue
        ufw allow "${p/-/:}/tcp" comment "shabah: extra" >/dev/null
        ufw allow "${p/-/:}/udp" comment "shabah: extra" >/dev/null
    done

    # safety net: ufw was off before, so turning it off again restores the old state
    (sleep 75; ufw --force disable >/dev/null 2>&1) &
    local guard=$!
    ufw --force enable >/dev/null
    echo
    echo -e "${green}Firewall is on.${plain} Open a NEW SSH connection to this server now to make sure you can still get in."
    read -t 60 -p "Type yes within 60 seconds to keep it (otherwise it turns off by itself): " ok
    if [[ "$ok" == "yes" ]]; then
        kill $guard 2>/dev/null
        /usr/local/shabah/shabah setting -firewall on >/dev/null
        echo -e "${green}Done. Firewall kept.${plain}"
        systemctl restart shabah 2>/dev/null   # re-sync inbound ports
    else
        echo
        echo -e "${yellow}No confirmation. The firewall will turn off in a few seconds; nothing is locked.${plain}"
    fi
}

# ---------- Panel access: public IP, SSH tunnel only, or HTTPS domain ----------
panel_info() {
    /usr/local/shabah/shabah setting -show true 2>/dev/null
}
panel_port() { panel_info | awk '/^port:/{print $2}'; }
panel_path() { panel_info | awk '/^webBasePath:/{print $2}'; }

server_ip() {
    local ip
    ip=$(curl -s4 --max-time 4 https://api.ipify.org 2>/dev/null)
    [[ -z "$ip" ]] && ip=$(hostname -I 2>/dev/null | awk '{print $1}')
    echo "$ip"
}

caddy_ensure() {
    command -v caddy &>/dev/null && return 0
    echo -e "${yellow}Installing Caddy (automatic HTTPS)...${plain}"
    if command -v apt-get &>/dev/null; then
        apt-get install -y -qq debian-keyring debian-archive-keyring apt-transport-https curl gnupg >/dev/null
        curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg --yes
        curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
        apt-get update -qq && apt-get install -y -qq caddy
    elif command -v dnf &>/dev/null; then
        dnf install -y -q 'dnf-command(copr)' && dnf copr enable -y @caddy/caddy && dnf install -y -q caddy
    else
        echo -e "${red}Please install Caddy manually: https://caddyserver.com/docs/install${plain}"
        return 1
    fi
    command -v caddy &>/dev/null
}

access_public() {
    /usr/local/shabah/shabah setting -listenIP 0.0.0.0 >/dev/null
    systemctl restart shabah
    local port=$(panel_port) path=$(panel_path)
    echo -e "${yellow}The panel is now reachable from the internet:${plain} http://$(server_ip):${port}${path}"
    echo -e "${yellow}Anyone can see the login page. Prefer the SSH tunnel or domain mode.${plain}"
}

access_private() {
    /usr/local/shabah/shabah setting -listenIP 127.0.0.1 >/dev/null
    systemctl restart shabah
    local port=$(panel_port) path=$(panel_path) ip=$(server_ip)
    local sshport=$(detect_ssh_ports 2>/dev/null | awk '{print $1}')
    [[ -z "$sshport" ]] && sshport=22
    echo -e "${green}The panel is now hidden from the internet.${plain} Open it through an SSH tunnel:"
    echo
    echo -e "  On a computer:  ${green}ssh -p ${sshport} -N -L ${port}:127.0.0.1:${port} root@${ip}${plain}"
    echo -e "  Then browse:    ${green}http://localhost:${port}${path}${plain}"
    echo
    echo -e "  In Termius: Port Forwarding > Local, local port ${port}, destination 127.0.0.1:${port}, host ${ip}"
    echo -e "  Passkeys work on http://localhost:${port} too."
    echo
    echo -e "${yellow}To make it public again later, run on the server: shabah access${plain}"
}

access_domain() {
    read -p "Domain for the panel (its DNS A record must point to this server): " domain
    domain=$(echo "$domain" | tr -d ' ' | tr 'A-Z' 'a-z')
    if ! [[ "$domain" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]]; then
        echo -e "${red}That does not look like a domain name.${plain}"; return 1
    fi
    local ip=$(server_ip) resolved
    resolved=$(getent ahostsv4 "$domain" 2>/dev/null | awk 'NR==1{print $1}')
    if [[ -n "$ip" && "$resolved" != "$ip" ]]; then
        echo -e "${yellow}Warning: ${domain} points to '${resolved:-nothing}', this server is ${ip}. HTTPS will fail until DNS is fixed.${plain}"
        confirm "Continue anyway?" "n" || return 1
    fi
    caddy_ensure || return 1

    local port=$(panel_port) path=$(panel_path)
    if [[ -z "$path" || "$path" == "/" ]]; then
        path="/$(tr -dc 'a-z0-9' </dev/urandom | head -c 18)/"
        /usr/local/shabah/shabah setting -webBasePath "$path" >/dev/null
    fi
    [[ "$path" != */ ]] && path="${path}/"

    local cf=/etc/caddy/Caddyfile
    if [[ -f "$cf" ]] && ! grep -q "managed by shabah" "$cf"; then
        cp -f "$cf" "${cf}.before-shabah"
        echo -e "Your previous Caddyfile was saved as ${cf}.before-shabah"
    fi
    cat > "$cf" <<CADDY
# managed by shabah (shabah access)
${domain} {
	encode gzip
	@panel path ${path}*
	handle @panel {
		reverse_proxy 127.0.0.1:${port}
	}
	handle {
		respond 404
	}
	log {
		output discard
	}
}
CADDY
    if command -v ufw &>/dev/null && ufw status | grep -q "Status: active"; then
        ufw allow 80/tcp comment "shabah: https certificate" >/dev/null
        ufw allow 443/tcp comment "shabah: panel https" >/dev/null
    fi
    /usr/local/shabah/shabah setting -listenIP 127.0.0.1 >/dev/null
    systemctl restart shabah
    systemctl enable caddy >/dev/null 2>&1
    if ! caddy validate --config "$cf" >/dev/null 2>&1 || ! systemctl restart caddy; then
        echo -e "${red}Caddy did not start. Check: journalctl -u caddy -n 50${plain}"
        echo -e "${yellow}The panel stays reachable through an SSH tunnel.${plain}"
        return 1
    fi
    echo -e "${green}Done.${plain} Open: ${green}https://${domain}${path}${plain}"
    echo -e "Anything else on ${domain} answers 404. The certificate is issued automatically on first visit."
    echo -e "Passkeys work on this address."
}

access_menu() {
    local listen=$(panel_info | awk '/^listen:/{ $1=""; sub(/^ /,""); print }')
    echo -e "Current: panel listens on ${green}${listen:-unknown}${plain}"
    echo -e "${green}\t1.${plain} Hidden, SSH tunnel only (recommended)"
    echo -e "${green}\t2.${plain} HTTPS domain (Caddy, everything else returns 404)"
    echo -e "${green}\t3.${plain} Public on the server IP (anyone can see the login page)"
    echo -e "${green}\t0.${plain} Back"
    read -p "Choose an option: " choice
    case "$choice" in
    1) access_private ;;
    2) access_domain ;;
    3) access_public ;;
    *) return 0 ;;
    esac
}

firewall_menu() {
    echo -e "${green}\t1.${plain} Smart firewall (keep only ports in use, recommended)"
    echo -e "${green}\t5.${plain} Install Firewall & open ports manually"
    echo -e "${green}\t2.${plain} Allowed List"
    echo -e "${green}\t3.${plain} Delete Ports from List"
    echo -e "${green}\t4.${plain} Turn ufw off completely"
    echo -e "${green}\t6.${plain} Stop Shabah from changing ufw (keeps current rules)"
    echo -e "${green}\t0.${plain} Back to Main Menu"
    read -p "Choose an option: " choice
    case "$choice" in
    0)
        show_menu
        ;;
    1)
        smart_firewall
        ;;
    5)
        open_ports
        ;;
    2)
        sudo ufw status
        ;;
    3)
        delete_ports
        ;;
    4)
        sudo ufw disable
        ;;
    6)
        /usr/local/shabah/shabah setting -firewall off
        ;;
    *) echo "Invalid choice" ;;
    esac
}

open_ports() {
    if ! command -v ufw &>/dev/null; then
        echo "ufw firewall is not installed. Installing now..."
        apt-get update
        apt-get install -y ufw
    else
        echo "ufw firewall is already installed"
    fi

    # Check if the firewall is inactive
    if ufw status | grep -q "Status: active"; then
        echo "firewall is already active"
    else
        # Open the necessary ports (SSH port detected, not assumed to be 22)
        for p in $(detect_ssh_ports); do ufw allow "${p}/tcp"; done
        ufw allow http
        ufw allow https
        local pp=$(/usr/local/shabah/shabah setting -show true 2>/dev/null | grep -Eo 'port: [0-9]+' | awk '{print $2}')
        [[ -n "$pp" ]] && ufw allow "${pp}/tcp"

        # Enable the firewall
        ufw --force enable
    fi

    # Prompt the user to enter a list of ports
    read -p "Enter the ports you want to open (e.g. 80,443,2053 or range 400-500): " ports

    # Check if the input is valid
    if ! [[ $ports =~ ^([0-9]+|[0-9]+-[0-9]+)(,([0-9]+|[0-9]+-[0-9]+))*$ ]]; then
        echo "Error: Invalid input. Please enter a comma-separated list of ports or a range of ports (e.g. 80,443,2053 or 400-500)." >&2
        exit 1
    fi

    # Open the specified ports using ufw
    IFS=',' read -ra PORT_LIST <<<"$ports"
    for port in "${PORT_LIST[@]}"; do
        if [[ $port == *-* ]]; then
            # Split the range into start and end ports
            start_port=$(echo $port | cut -d'-' -f1)
            end_port=$(echo $port | cut -d'-' -f2)
            # Loop through the range and open each port
            for ((i = start_port; i <= end_port; i++)); do
                ufw allow $i
            done
        else
            ufw allow "$port"
        fi
    done

    # Confirm that the ports are open
    ufw status | grep $ports
}

delete_ports() {
    # Prompt the user to enter the ports they want to delete
    read -p "Enter the ports you want to delete (e.g. 80,443,2053 or range 400-500): " ports

    # Check if the input is valid
    if ! [[ $ports =~ ^([0-9]+|[0-9]+-[0-9]+)(,([0-9]+|[0-9]+-[0-9]+))*$ ]]; then
        echo "Error: Invalid input. Please enter a comma-separated list of ports or a range of ports (e.g. 80,443,2053 or 400-500)." >&2
        exit 1
    fi

    # Delete the specified ports using ufw
    IFS=',' read -ra PORT_LIST <<<"$ports"
    for port in "${PORT_LIST[@]}"; do
        if [[ $port == *-* ]]; then
            # Split the range into start and end ports
            start_port=$(echo $port | cut -d'-' -f1)
            end_port=$(echo $port | cut -d'-' -f2)
            # Loop through the range and delete each port
            for ((i = start_port; i <= end_port; i++)); do
                ufw delete allow $i
            done
        else
            ufw delete allow "$port"
        fi
    done

    # Confirm that the ports are deleted
    echo "Deleted the specified ports:"
    ufw status | grep $ports
}

bbr_menu() {
    echo -e "${green}\t1.${plain} Enable BBR"
    echo -e "${green}\t2.${plain} Disable BBR"
    echo -e "${green}\t0.${plain} Back to Main Menu"
    read -p "Choose an option: " choice
    case "$choice" in
    0)
        show_menu
        ;;
    1)
        enable_bbr
        ;;
    2)
        disable_bbr
        ;;
    *) echo "Invalid choice" ;;
    esac
}

disable_bbr() {

    if ! grep -q "net.core.default_qdisc=fq" /etc/sysctl.conf || ! grep -q "net.ipv4.tcp_congestion_control=bbr" /etc/sysctl.conf; then
        echo -e "${yellow}BBR is not currently enabled.${plain}"
        exit 0
    fi

    # Replace BBR with CUBIC configurations
    sed -i 's/net.core.default_qdisc=fq/net.core.default_qdisc=pfifo_fast/' /etc/sysctl.conf
    sed -i 's/net.ipv4.tcp_congestion_control=bbr/net.ipv4.tcp_congestion_control=cubic/' /etc/sysctl.conf

    # Apply changes
    sysctl -p

    # Verify that BBR is replaced with CUBIC
    if [[ $(sysctl net.ipv4.tcp_congestion_control | awk '{print $3}') == "cubic" ]]; then
        echo -e "${green}BBR has been replaced with CUBIC successfully.${plain}"
    else
        echo -e "${red}Failed to replace BBR with CUBIC. Please check your system configuration.${plain}"
    fi
}

enable_bbr() {
    if grep -q "net.core.default_qdisc=fq" /etc/sysctl.conf && grep -q "net.ipv4.tcp_congestion_control=bbr" /etc/sysctl.conf; then
        echo -e "${green}BBR is already enabled!${plain}"
        exit 0
    fi

    # Check the OS and install necessary packages
    case "${release}" in
    ubuntu | debian | armbian)
        apt-get update && apt-get install -yqq --no-install-recommends ca-certificates
        ;;
    centos | almalinux | rocky | ol)
        yum -y update && yum -y install ca-certificates
        ;;
    fedora | amzn)
        dnf -y update && dnf -y install ca-certificates
        ;;
    arch | manjaro | parch)
        pacman -Sy --noconfirm ca-certificates
        ;;
    *)
        echo -e "${red}Unsupported operating system. Please check the script and install the necessary packages manually.${plain}\n"
        exit 1
        ;;
    esac

    # Enable BBR
    echo "net.core.default_qdisc=fq" | tee -a /etc/sysctl.conf
    echo "net.ipv4.tcp_congestion_control=bbr" | tee -a /etc/sysctl.conf

    # Apply changes
    sysctl -p

    # Verify that BBR is enabled
    if [[ $(sysctl net.ipv4.tcp_congestion_control | awk '{print $3}') == "bbr" ]]; then
        echo -e "${green}BBR has been enabled successfully.${plain}"
    else
        echo -e "${red}Failed to enable BBR. Please check your system configuration.${plain}"
    fi
}

update_geo() {
    cd /usr/local/shabah/bin
    echo -e "${green}\t1.${plain} Update Geofiles [Recommended choice] "
    echo -e "${green}\t2.${plain} Download from optional jsDelivr CDN "
    echo -e "${green}\t0.${plain} Back To Main Menu "
    read -p "Select: " select

    case "$select" in
    0)
        show_menu
        ;;

    1)
        wget -N "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget -N "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://github.com/chocolate4u/Iran-v2ray-rules/releases/latest/download/geoip.dat" -O /tmp/wget && mv /tmp/wget geoip_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://github.com/chocolate4u/Iran-v2ray-rules/releases/latest/download/geosite.dat" -O /tmp/wget && mv /tmp/wget geosite_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        echo -e "${green}Files are updated.${plain}"
        confirm_restart
        ;;

    2)
        wget -N "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geoip.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget -N "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geosite.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://cdn.jsdelivr.net/gh/chocolate4u/Iran-v2ray-rules@release/geoip.dat" -O /tmp/wget && mv /tmp/wget geoip_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://cdn.jsdelivr.net/gh/chocolate4u/Iran-v2ray-rules@release/geosite.dat" -O /tmp/wget && mv /tmp/wget geosite_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        echo -e "${green}Files are updated.${plain}"
        confirm_restart
        ;;

    *)
        LOGE "Please enter a correct number [0-2]\n"
        update_geo
        ;;
    esac
}

run_speedtest() {
    # Check if Speedtest is already installed
    if ! command -v speedtest &>/dev/null; then
        # If not installed, install it
        local pkg_manager=""
        local speedtest_install_script=""

        if command -v dnf &>/dev/null; then
            pkg_manager="dnf"
            speedtest_install_script="https://packagecloud.io/install/repositories/ookla/speedtest-cli/script.rpm.sh"
        elif command -v yum &>/dev/null; then
            pkg_manager="yum"
            speedtest_install_script="https://packagecloud.io/install/repositories/ookla/speedtest-cli/script.rpm.sh"
        elif command -v apt-get &>/dev/null; then
            pkg_manager="apt-get"
            speedtest_install_script="https://packagecloud.io/install/repositories/ookla/speedtest-cli/script.deb.sh"
        elif command -v apt &>/dev/null; then
            pkg_manager="apt"
            speedtest_install_script="https://packagecloud.io/install/repositories/ookla/speedtest-cli/script.deb.sh"
        fi

        if [[ -z $pkg_manager ]]; then
            echo "Error: Package manager not found. You may need to install Speedtest manually."
            return 1
        else
            curl -s $speedtest_install_script | bash
            $pkg_manager install -y speedtest
        fi
    fi

    # Run Speedtest
    speedtest
}

show_usage() {
    echo "Shabah Control Menu Usage"
    echo "------------------------------------------"
    echo "SUBCOMMANDS:"
    echo "shabah              - Admin Management Script"
    echo "shabah start        - Start"
    echo "shabah stop         - Stop"
    echo "shabah restart      - Restart"
    echo "shabah restart-xray - Restart xray-core"
    echo "shabah status       - Current Status"
    echo "shabah settings     - Current Settings"
    echo "shabah enable       - Enable Autostart on OS Startup"
    echo "shabah disable      - Disable Autostart on OS Startup"
    echo "shabah log          - Check Logs"
    echo "shabah update       - Update"
    echo "shabah install      - Install"
    echo "shabah uninstall    - Uninstall"
    echo "shabah firewall     - Smart firewall (close unused ports)"
    echo "shabah access       - Hide the panel, use a domain, or make it public"
    echo "shabah node         - Join a server network: node join <code> | status | leave"
    echo "shabah help         - Control Menu Usage"
    echo "------------------------------------------"
}

show_menu() {
    echo -e "
  ${green}Shabah Admin Management Script ${plain}
————————————————
  ${green}0.${plain} Exit 
————————————————
  ${green}1.${plain} Install
  ${green}2.${plain} Update
  ${green}3.${plain} Legacy Version
  ${green}4.${plain} Uninstall
————————————————
  ${green}5.${plain} Reset Username and Password
  ${green}6.${plain} Reset Web Base Path
  ${green}7.${plain} Reset Panel Settings
  ${green}8.${plain} Set Panel Port
  ${green}9.${plain} View Panel Settings
————————————————
  ${green}10.${plain} Start
  ${green}11.${plain} Stop
  ${green}12.${plain} Restart
  ${green}13.${plain} Restart Xray
  ${green}14.${plain} Check State
  ${green}15.${plain} Check Logs
————————————————
  ${green}16.${plain} Enable Autostart
  ${green}17.${plain} Disable Autostart
————————————————
  ${green}18.${plain} SSL Certificate Management
  ${green}19.${plain} Cloudflare SSL Certificate
  ${green}20.${plain} Firewall Management
————————————————
  ${green}21.${plain} Enable or Disable BBR
  ${green}22.${plain} Update Geo Files
  ${green}23.${plain} Speedtest by Ookla
  ${green}24.${plain} Panel Access (hide panel / domain / public)
 "
    show_status
    echo && read -p "Please enter your selection [0-24]: " num

    case "${num}" in
    0)
        exit 0
        ;;
    1)
        check_uninstall && install
        ;;
    2)
        check_install && update
        ;;
    3)
        check_install && legacy_version
        ;;
    4)
        check_install && uninstall
        ;;
    5)
        check_install && reset_user
        ;;
    6)
        check_install && reset_webbasepath
        ;;
    7)
        check_install && reset_config
        ;;
    8)
        check_install && set_port
        ;;
    9)
        check_install && check_config && get_uri
        ;;
    10)
        check_install && start
        ;;
    11)
        check_install && stop
        ;;
    12)
        check_install && restart
        ;;
    13)
        check_install && restart_xray
        ;;
    14)
        check_install && status
        ;;
    15)
        check_install && show_log
        ;;
    16)
        check_install && enable
        ;;
    17)
        check_install && disable
        ;;
    18)
        ssl_cert_issue_main
        ;;
    19)
        ssl_cert_issue_CF
        ;;
    20)
        firewall_menu
        ;;
    21)
        bbr_menu
        ;;
    22)
        update_geo
        ;;
    23)
        run_speedtest
        ;;
    24)
        check_install && access_menu
        ;;
    *)
        LOGE "Please enter the correct number [0-24]"
        ;;
    esac
}

if [[ $# > 0 ]]; then
    case $1 in
    "start")
        check_install 0 && start 0
        ;;
    "stop")
        check_install 0 && stop 0
        ;;
    "restart")
        check_install 0 && restart 0
        ;;
    "restart-xray")
        check_install 0 && restart_xray 0
        ;;
    "status")
        check_install 0 && status 0
        ;;
    "settings")
        check_install 0 && check_config 0 && get_uri 0
        ;;
    "enable")
        check_install 0 && enable 0
        ;;
    "disable")
        check_install 0 && disable 0
        ;;
    "log")
        check_install 0 && show_log 0
        ;;
    "update")
        check_install 0 && update 0
        ;;
    "install")
        check_uninstall 0 && install 0
        ;;
    "uninstall")
        check_install 0 && uninstall 0
        ;;
    "firewall")
        check_install 0 && smart_firewall
        ;;
    "node")
        check_install 0 && /usr/local/shabah/shabah node "${@:2}" && [[ "$2" == "join" || "$2" == "leave" ]] && restart 0
        ;;
    "access")
        if check_install 0; then
            case "$2" in
            private) access_private ;;
            domain) access_domain ;;
            public) access_public ;;
            *) access_menu ;;
            esac
        fi
        ;;
    *) show_usage ;;
    esac
else
    show_menu
fi
