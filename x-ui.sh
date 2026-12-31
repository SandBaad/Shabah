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

function LOGD() { ui_note "$*"; }
function LOGE() { ui_bad "$*"; }
function LOGI() { ui_good "$*"; }

# check root
[[ $EUID -ne 0 ]] && LOGE "Run this as root: sudo shabah" && exit 1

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

confirm() {
    local temp preset="${2// /}"
    if [[ $# -gt 1 ]]; then
        echo
        read -rp "  ${ui_ask} $1 ${dim}[$([[ "$preset" == [yY] ]] && echo Y/n || echo y/N)]${plain} " temp
        [[ -z "$temp" ]] && temp="$preset"
    else
        read -rp "  ${ui_ask} $1 ${dim}[y/n]${plain} " temp
    fi
    [[ "$temp" == [yY] ]]
}

# ask_first DO QUESTION: for what cuts everybody off and is one wrong number
# away in the menu. The commands (shabah stop) do not ask. Stopped already:
# nobody to cut off.
ask_first() {
    check_status
    if [[ $? != 0 ]] || confirm "$2" "n"; then
        "$1"
    else
        show_menu
    fi
}

confirm_restart() {
    confirm "Restart the panel now? Clients reconnect within seconds." "y"
    if [[ $? == 0 ]]; then
        restart
    else
        show_menu
    fi
}

before_show_menu() {
    echo
    read -rp "  ${dim}Enter: back to the menu${plain} "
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
    local now=$(panel_version)
    ui_note "Shabah ${now:-?} is installed. Everything you have set up stays."
    confirm "Install the newest version now?" "y"
    if [[ $? != 0 ]]; then
        LOGE "Cancelled"
        if [[ $# == 0 ]]; then
            before_show_menu
        fi
        return 0
    fi
    # a panel on a test version stays with the test versions, never goes back
    local channel=""
    [[ "$now" == *-dev.* ]] && channel="dev"
    bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh) $channel
    if [[ $? == 0 ]]; then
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
    echo
    ui_good "Shabah is removed from this server"
    printf '\n  %sTo install it again:%s\n  bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh)\n\n' "$dim" "$plain"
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

    read -rp "  ${ui_ask} New username ${dim}[Enter: a random one]${plain} " config_account
    [[ -z $config_account ]] && config_account=$(gen_random_string 10)
    read -rp "  ${ui_ask} New password ${dim}[Enter: a random one]${plain} " config_password
    [[ -z $config_password ]] && config_password=$(gen_random_string 18)
    /usr/local/shabah/shabah setting -username "${config_account}" -password "${config_password}" >/dev/null 2>&1 || { ui_bad "The login could not be changed"; return 1; }
    echo
    ui_fact "Username" "$config_account"
    ui_fact "Password" "$config_password"
    printf '\n  %sKeep it safe, it is not shown again on its own.%s\n' "$dim" "$plain"
    confirm "Also turn off two-step verification (use this if you lost your authenticator app)?" "n"
    if [[ $? == 0 ]]; then
        /usr/local/shabah/shabah setting -resetTwoFactor
    fi

    confirm_restart
}

gen_random_string() {
    local length="$1"
    local random_string=$(LC_ALL=C head -c 8192 /dev/urandom | tr -dc 'a-zA-Z0-9' | head -c "$length")
    echo "$random_string"
}

reset_webbasepath() {
    confirm "Give the panel a new secret path? The old address stops working." "n" || return 0

    config_webBasePath=$(gen_random_string 10)

    # Apply the new web base path setting
    /usr/local/shabah/shabah setting -webBasePath "${config_webBasePath}" >/dev/null 2>&1

    echo
    ui_fact "Path" "/${config_webBasePath}/"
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
    ui_good "All panel settings are back to the defaults. The port is 54321."
    confirm_restart
}

check_config() {
    info=$(/usr/local/shabah/shabah setting -show true 2>/dev/null)
    if [[ $? != 0 ]]; then
        LOGE "Get current settings error, please check logs"
        show_menu
    fi
    echo
    printf '%s\n' "$info" | while IFS= read -r l; do
        case "$l" in
        username:*) ui_fact "Username" "${l#*: }" ;;
        password:*) ui_fact "Password" "${l#*: }" ;;
        port:*) ui_fact "Port" "${l#*: }" ;;
        listen:*) ui_fact "Reachable" "${l#*: }" ;;
        webBasePath:*) ui_fact "Path" "${l#*: }" ;;
        esac
    done
}

get_uri() {
    info=$(/usr/local/shabah/shabah uri 2>/dev/null)
    if [[ $? != 0 ]]; then
        LOGE "Get current uri error"
        show_menu
    fi
    printf '\n  %sYour panel%s\n\n' "$bold" "$plain"
    printf '%s\n' "$info" | while IFS= read -r l; do [[ -n "$l" ]] && printf '  %s%s%s %s\n' "$dim" "$ui_edge" "$plain" "$l"; done
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

set_port() {
    echo; read -rp "  ${ui_ask} New port ${dim}[1-65535]${plain} " port
    if [[ -z "${port}" ]]; then
        LOGD "Cancelled"
        before_show_menu
    else
        /usr/local/shabah/shabah setting -port "${port}" >/dev/null 2>&1 && ui_good "The panel moves to port ${port} with the next restart"
        confirm_restart
    fi
}

start() {
    check_status
    if [[ $? == 0 ]]; then
        LOGI "The panel is running already"
    else
        ui_run "Starting Shabah" do_start || LOGD "See what happened: shabah log"
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

stop() {
    check_status
    if [[ $? == 1 ]]; then
        LOGI "The panel is stopped already"
    else
        ui_run "Stopping Shabah and Xray" do_stop
    fi

    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

restart() {
    ui_run "Restarting Shabah and Xray" do_restart || LOGD "See what happened: shabah log"
    if [[ $# == 0 ]]; then
        before_show_menu
    fi
}

restart_xray() {
    ui_run "Restarting Xray" bash -c 'systemctl reload shabah && sleep 2'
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
    menu_cell "1|Debug Log" 1; echo
    menu_cell "2|Clear All logs" 1; echo
    menu_cell "0|Back to Main Menu" 1; echo
    read -rp "  ${ui_ask} Your choice: " choice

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

panel_version() { timeout 5 /usr/local/shabah/shabah -v 2>/dev/null | tail -1 | tr -d '[:space:]'; }

# until the panel is in the state that was asked for (0 running, 1 stopped)
wait_for() {
    local want=$1 i
    for ((i = 0; i < 30; i++)); do
        check_status
        [[ $? == "$want" ]] && return 0
        sleep 0.5
    done
    return 1
}
do_start() { systemctl start shabah; wait_for 0; }
do_stop() { systemctl stop shabah; wait_for 1; }
do_restart() { systemctl restart shabah; sleep 1; wait_for 0; }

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
    temp=$(systemctl is-enabled shabah 2>/dev/null)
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
    status_line
    echo
}

show_enable_status() {
    if check_enabled; then LOGI "Starts with the server"; else LOGD "Does not start with the server"; fi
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
    if check_xray_status; then LOGI "Xray is running"; else LOGE "Xray is not running"; fi
}

# "● Panel  ● Xray  ● Starts with the server", each in the color of its state
lamp() { printf '%s%s%s %s  ' "$1" "$ui_dot" "$plain" "$2"; }
status_line() {
    check_status
    local st=$?
    if [[ $st == 2 ]]; then
        lamp "$red" "Not installed"
        return
    fi
    if [[ $st == 0 ]]; then lamp "$green" "Panel"; else lamp "$red" "Panel stopped"; fi
    if check_xray_status; then lamp "$green" "Xray"; else lamp "$red" "Xray stopped"; fi
    if check_enabled; then lamp "$green" "Autostart"; else lamp "$yellow" "No autostart"; fi
}
core_version() {
    local f
    for f in /usr/local/shabah/bin/xray-linux-*; do
        [[ -x "$f" ]] && timeout 5 "$f" version 2>/dev/null | awk 'NR == 1 {print $2}' && return
    done
}
version_line() {
    local v x
    v=$(panel_version); x=$(core_version)
    [[ -n "$v" ]] && printf 'Shabah %s' "$v"
    [[ -n "$x" ]] && printf ' %s Xray %s' "$ui_sep" "$x"
}
# one line when all is well, else a line for everything that is not
trouble_lines() {
    check_status
    local st=$? bad=0
    [[ $st == 2 ]] && lamp "$red" "Not installed" && return
    [[ $st == 0 ]] || { lamp "$red" "Panel stopped"; echo; bad=1; }
    check_xray_status || { lamp "$red" "Xray stopped"; echo; bad=1; }
    check_enabled || { lamp "$yellow" "No autostart"; echo; bad=1; }
    [[ $bad == 0 ]] && lamp "$green" "Everything runs"
}

# ---------- how the server is doing ----------
now_ms() {
    local t=${EPOCHREALTIME/[.,]/}
    if [[ -n "$t" ]]; then echo "${t:0:-3}"; else date +%s%3N; fi # bash 4 has no such clock
}
# "time busy total received sent": the processor's ticks, and the bytes of the
# interfaces that lead to the internet
read_load() {
    local cpu net dev
    cpu=$(awk '/^cpu /{t = 0; for (i = 2; i <= 9; i++) t += $i; print t - $5 - $6, t; exit}' /proc/stat 2>/dev/null)
    dev=$( (awk '$2 == "00000000" {print $1}' /proc/net/route; awk '$1 == "00000000000000000000000000000000" && $2 == "00" && $NF != "lo" {print $NF}' /proc/net/ipv6_route) 2>/dev/null | sort -u | tr '\n' ' ')
    net=$(awk -v d=" $dev" '{sub(":", " ")} index(d, " " $1 " ") {r += $2; s += $10} END {printf "%.0f %.0f", r, s}' /proc/net/dev 2>/dev/null)
    echo "$(now_ms) ${cpu:-0 0} ${net:-0 0}"
}
human_rate() { awk -v b="$1" 'BEGIN {if (b >= 1048576) printf "%.1f MB/s", b / 1048576; else printf "%.0f KB/s", b / 1024}'; }
# load_bar name percent text width
load_bar() {
    local i full='' rest='' n=$(($2 * $4 / 100)) color="$bold"
    [[ $2 -gt 0 && $n == 0 ]] && n=1
    [[ $2 -ge 90 ]] && color="$red"
    for ((i = 0; i < $4; i++)); do if ((i < n)); then full+="$ui_line"; else rest+="$ui_line"; fi; done
    printf '%s%-4s%s  %s%s%s%s%s%s  %s' "$dim" "$1" "$plain" "$color" "$full" "$plain" "$dim" "$rest" "$plain" "$3"
}
# load_lines before after width: processor, memory, disk, an empty line, traffic.
# Without a reading from before, what needs two of them is left open
load_lines() {
    local t0=0 b0=0 a0=0 r0=0 s0=0 t1 b1 a1 r1 s1 cpu mem disk on down up pad
    [[ -n "$1" ]] && read -r t0 b0 a0 r0 s0 <<<"$1"
    read -r t1 b1 a1 r1 s1 <<<"$2"
    shift
    cpu=$((a1 > a0 ? (b1 - b0) * 100 / (a1 - a0) : 0))
    mem=($(awk '/^MemTotal/{t = $2} /^MemAvailable/{a = $2} END {u = t - a; m = t < 4194304; printf "%d %s", t ? u * 100 / t : 0, m ? sprintf("%.0f of %.0f MB", u / 1024, t / 1024) : sprintf("%.1f of %.1f GB", u / 1048576, t / 1048576)}' /proc/meminfo))
    disk=($(df -Pk / | awk 'NR == 2 {u = $2 - $4; printf "%d %.0f of %.0f GB", $2 ? u * 100 / $2 : 0, u / 1048576, $2 / 1048576}'))
    if [[ $t0 == 0 ]]; then load_bar CPU 0 "…" "$2"; else load_bar CPU "$cpu" "${cpu}%" "$2"; fi; echo
    load_bar RAM "${mem[0]}" "${mem[*]:1}" "$2"; echo
    load_bar Disk "${disk[0]}" "${disk[*]:1}" "$2"; echo
    echo
    down='…'; up='…'
    [[ $t0 == 0 ]] || ((t1 <= t0)) || { down=$(human_rate $(((r1 - r0) * 1000 / (t1 - t0)))); up=$(human_rate $(((s1 - s0) * 1000 / (t1 - t0)))); }
    printf '%s %s  %s %s' "$ui_down" "$down" "$ui_up" "$up"
    pad=$(($2 + 7 - ${#down} - ${#up})) # the online number under the ones above
    on=$(cat /run/shabah/online 2>/dev/null)
    if [[ "$on" =~ ^[0-9]+$ ]] && check_status; then
        printf '%*s%s%s%s %s online' $((pad > 2 ? pad : 2)) '' "$green" "$ui_dot" "$plain" "$on"
    fi
    echo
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
    menu_cell "1|Get SSL" 1; echo
    menu_cell "2|Revoke" 1; echo
    menu_cell "3|Force Renew" 1; echo
    menu_cell "4|Show Existing Domains" 1; echo
    menu_cell "5|Set Cert paths for the panel" 1; echo
    menu_cell "0|Back to Main Menu" 1; echo

    read -rp "  ${ui_ask} Your choice: " choice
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
            read -rp "  ${ui_ask} Please enter a domain from the list to revoke the certificate: " domain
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
            read -rp "  ${ui_ask} Please enter a domain from the list to renew the SSL certificate: " domain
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
            read -rp "  ${ui_ask} Please choose a domain to set the panel paths: " domain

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
    read -rp "  ${ui_ask} Please enter your domain name: " domain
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
    read -rp "  ${ui_ask} Please choose which port to use (default is 80): " WebPort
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
    read -rp "  ${ui_ask} Would you like to set this certificate for the panel? (y/n): " setPanel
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
        read -rp "  ${ui_ask} Input your domain here:" CF_Domain
        LOGD "Your domain name is set to:${CF_Domain}"
        LOGD "Please set the API key:"
        read -rp "  ${ui_ask} Input your key here:" CF_GlobalKey
        LOGD "Your API key is:${CF_GlobalKey}"
        LOGD "Please set up registered email:"
        read -rp "  ${ui_ask} Input your email here:" CF_AccountEmail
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
            ui_note "ufw is not installed and this server also runs:${others}."
            ui_note "Shabah will not install a host firewall here, so nothing else gets cut off."
            return 0
        fi
        ui_note "Installing ufw..."
        if command -v apt-get &>/dev/null; then apt-get update -qq && apt-get install -y -qq ufw
        elif command -v dnf &>/dev/null; then dnf install -y -q ufw
        elif command -v yum &>/dev/null; then yum install -y -q epel-release && yum install -y -q ufw
        else ui_bad "Could not install ufw on this system."; return 1; fi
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
        ui_note "This server also runs:${others}."
        ui_note "Turning on a block-everything firewall here could cut that traffic, so Shabah will not do it."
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
    ui_good "These ports are in use on this server and will stay open:"
    for p in $(printf '%s\n' "${!keep[@]}" | sort -t/ -k1,1n); do
        printf "   %-14s %s\n" "$p" "${keep[$p]}"
    done
    ui_note "Everything else coming in from the internet will be blocked."
    echo -e "Ports of inbounds you create later in the panel are opened automatically."
    echo
    read -rp "  ${ui_ask} Extra ports to keep open, e.g. a tunnel port (443,8443 or 2000-2010), or Enter for none: " extra
    if [[ -n "$extra" ]]; then
        if ! [[ $extra =~ ^([0-9]+|[0-9]+-[0-9]+)(,([0-9]+|[0-9]+-[0-9]+))*$ ]]; then
            ui_bad "Invalid port list."; return 1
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
        ui_good "Done. Firewall kept."
        systemctl restart shabah 2>/dev/null   # re-sync inbound ports
    else
        echo
        ui_note "No confirmation. The firewall will turn off in a few seconds; nothing is locked."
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
    ui_note "Installing Caddy (automatic HTTPS)..."
    if command -v apt-get &>/dev/null; then
        apt-get install -y -qq debian-keyring debian-archive-keyring apt-transport-https curl gnupg >/dev/null
        curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg --yes
        curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
        apt-get update -qq && apt-get install -y -qq caddy
    elif command -v dnf &>/dev/null; then
        dnf install -y -q 'dnf-command(copr)' && dnf copr enable -y @caddy/caddy && dnf install -y -q caddy
    else
        ui_bad "Please install Caddy manually: https://caddyserver.com/docs/install"
        return 1
    fi
    command -v caddy &>/dev/null
}

access_public() {
    /usr/local/shabah/shabah setting -listenIP 0.0.0.0 >/dev/null
    systemctl restart shabah
    local port=$(panel_port) path=$(panel_path)
    ui_note "Everybody on the internet can see the login page now. A domain or SSH is safer."
    ui_fact "Address" "http://$(server_ip):${port}${path}"
}

access_private() {
    /usr/local/shabah/shabah setting -listenIP 127.0.0.1 >/dev/null
    systemctl restart shabah
    local port=$(panel_port) path=$(panel_path) ip=$(server_ip)
    local sshport=$(detect_ssh_ports 2>/dev/null | awk '{print $1}')
    [[ -z "$sshport" ]] && sshport=22
    ui_good "The panel is hidden from the internet. Only SSH opens it."
    printf '\n  %sOn your computer%s\n\n' "$bold" "$plain"
    printf '  %s1%s  Run this and leave it open:\n     %sssh -p %s -N -L %s:127.0.0.1:%s root@%s%s\n\n' "$green" "$plain" "$bold" "$sshport" "$port" "$port" "$ip" "$plain"
    printf '  %s2%s  Open this in the browser:\n     %shttp://localhost:%s%s%s\n\n' "$green" "$plain" "$bold" "$port" "$path" "$plain"
    printf '  %sTermius: Port Forwarding, Local, port %s to 127.0.0.1:%s%s\n' "$dim" "$port" "$port" "$plain"
    printf '  %sAnother way in: shabah access%s\n' "$dim" "$plain"
}

access_domain() {
    read -rp "  ${ui_ask} Domain that points to this server: " domain
    domain=$(echo "$domain" | tr -d ' ' | tr 'A-Z' 'a-z')
    if ! [[ "$domain" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]]; then
        ui_bad "That does not look like a domain name."; return 1
    fi
    local ip=$(server_ip) resolved
    resolved=$(getent ahostsv4 "$domain" 2>/dev/null | awk 'NR==1{print $1}')
    if [[ -n "$ip" && "$resolved" != "$ip" ]]; then
        ui_note "${domain} points to '${resolved:-nothing}', this server is ${ip}. HTTPS will fail until DNS is fixed."
        confirm "Continue anyway?" "n" || return 1
    fi
    caddy_ensure || return 1

    local port=$(panel_port) path=$(panel_path)
    if [[ -z "$path" || "$path" == "/" ]]; then
        path="/$(head -c 8192 /dev/urandom | tr -dc 'a-z0-9' | head -c 18)/"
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
        ui_bad "Caddy did not start. Check: journalctl -u caddy -n 50"
        ui_note "The panel stays reachable through an SSH tunnel."
        return 1
    fi
    ui_good "The panel has its own address now"
    ui_fact "Address" "https://${domain}${path}"
    printf '\n  %sAnything else on this domain answers 404. The certificate comes with the first visit.%s\n' "$dim" "$plain"
}

access_menu() {
    local listen=$(panel_info | awk '/^listen:/{ $1=""; sub(/^ /,""); print }')
    ui_fact "Now" "${listen:-unknown}"; echo
    menu_cell "1|Hidden, SSH tunnel only (recommended)" 1; echo
    menu_cell "2|HTTPS domain (Caddy, everything else returns 404)" 1; echo
    menu_cell "3|Public on the server IP (anyone can see the login page)" 1; echo
    menu_cell "0|Back" 1; echo
    read -rp "  ${ui_ask} Your choice: " choice
    case "$choice" in
    1) access_private ;;
    2) access_domain ;;
    3) access_public ;;
    *) return 0 ;;
    esac
}

firewall_menu() {
    menu_cell "1|Smart firewall (keep only ports in use, recommended)" 1; echo
    menu_cell "5|Install Firewall & open ports manually" 1; echo
    menu_cell "2|Allowed List" 1; echo
    menu_cell "3|Delete Ports from List" 1; echo
    menu_cell "4|Turn ufw off completely" 1; echo
    menu_cell "6|Stop Shabah from changing ufw (keeps current rules)" 1; echo
    menu_cell "0|Back to Main Menu" 1; echo
    read -rp "  ${ui_ask} Your choice: " choice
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
    read -rp "  ${ui_ask} Enter the ports you want to open (e.g. 80,443,2053 or range 400-500): " ports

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
    read -rp "  ${ui_ask} Enter the ports you want to delete (e.g. 80,443,2053 or range 400-500): " ports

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
    menu_cell "1|Enable BBR" 1; echo
    menu_cell "2|Disable BBR" 1; echo
    menu_cell "0|Back to Main Menu" 1; echo
    read -rp "  ${ui_ask} Your choice: " choice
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
        ui_note "BBR is not currently enabled."
        exit 0
    fi

    # Replace BBR with CUBIC configurations
    sed -i 's/net.core.default_qdisc=fq/net.core.default_qdisc=pfifo_fast/' /etc/sysctl.conf
    sed -i 's/net.ipv4.tcp_congestion_control=bbr/net.ipv4.tcp_congestion_control=cubic/' /etc/sysctl.conf

    # Apply changes
    sysctl -p

    # Verify that BBR is replaced with CUBIC
    if [[ $(sysctl net.ipv4.tcp_congestion_control | awk '{print $3}') == "cubic" ]]; then
        ui_good "BBR has been replaced with CUBIC successfully."
    else
        ui_bad "Failed to replace BBR with CUBIC. Please check your system configuration."
    fi
}

enable_bbr() {
    if grep -q "net.core.default_qdisc=fq" /etc/sysctl.conf && grep -q "net.ipv4.tcp_congestion_control=bbr" /etc/sysctl.conf; then
        ui_good "BBR is already enabled!"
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
        ui_good "BBR has been enabled successfully."
    else
        ui_bad "Failed to enable BBR. Please check your system configuration."
    fi
}

update_geo() {
    cd /usr/local/shabah/bin
    menu_cell "1|Update Geofiles [Recommended choice]" 1; echo
    menu_cell "2|Download from optional jsDelivr CDN" 1; echo
    menu_cell "0|Back To Main Menu" 1; echo
    read -rp "  ${ui_ask} Select: " select

    case "$select" in
    0)
        show_menu
        ;;

    1)
        wget -N "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget -N "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://github.com/chocolate4u/Iran-v2ray-rules/releases/latest/download/geoip.dat" -O /tmp/wget && mv /tmp/wget geoip_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://github.com/chocolate4u/Iran-v2ray-rules/releases/latest/download/geosite.dat" -O /tmp/wget && mv /tmp/wget geosite_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        ui_good "Files are updated."
        confirm_restart
        ;;

    2)
        wget -N "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geoip.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget -N "https://cdn.jsdelivr.net/gh/Loyalsoldier/v2ray-rules-dat@release/geosite.dat" && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://cdn.jsdelivr.net/gh/chocolate4u/Iran-v2ray-rules@release/geoip.dat" -O /tmp/wget && mv /tmp/wget geoip_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        wget "https://cdn.jsdelivr.net/gh/chocolate4u/Iran-v2ray-rules@release/geosite.dat" -O /tmp/wget && mv /tmp/wget geosite_IR.dat && echo -e "${green}Success${plain}\n" || echo -e "${red}Failure${plain}\n"
        ui_good "Files are updated."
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
    ui_logo "${dim}$(version_line)${plain}"
    local c t
    while IFS='|' read -r c t; do
        if [[ "$c" == "#"* ]]; then printf '\n  %s%s%s\n' "$bold" "${c#\#}" "$plain"; else printf '  shabah %-13s %s%s%s\n' "$c" "$dim" "$t" "$plain"; fi
    done <<'LIST'
#Panel
|the menu
update|install the newest version
settings|address, port and the other settings
access|hide the panel, use a domain, or make it public
firewall|close the ports nobody uses
#Service
start|start the panel
stop|stop the panel; everybody is cut off
restart|restart the panel and Xray
restart-xray|only Xray
status|is it running
log|what it wrote lately
enable|start with the server
disable|do not start with the server
cert-off|open the panel without its certificate
#Server network
node join|join a main panel
node status|the state of this server in its network
node leave|leave the network
#Installation
install|install Shabah
uninstall|remove it with all its data
LIST
    echo
}

# one entry of a menu, "number|text", in a column of the given width
menu_cell() {
    local n="${1%%|*}" t="${1#*|}" w="$2"
    if [[ -z "$n" ]]; then printf '     %s%-*s%s' "$bold" "$w" "$t" "$plain"; else printf '  %s%2s%s %-*s' "$green" "$n" "$plain" "$w" "$t"; fi
}
# The menu is numbered from top to bottom. What a number does is found by its
# name, so an entry can be added or moved without touching anything else.
MENU_PANEL=("install|Install" "update|Update" "version|Another version" "uninstall|Uninstall" "settings|Address, settings" "access|Who can reach it")
MENU_LOGIN=("login|New login" "path|New secret path" "port|Panel port" "reset|Reset settings")
MENU_SERVICE=("start|Start" "stop|Stop" "restart|Restart" "restart-xray|Restart Xray" "state|State" "logs|Logs" "autostart-on|Autostart on" "autostart-off|Autostart off")
MENU_SERVER=("ssl|SSL certificate" "ssl-cf|SSL, Cloudflare" "firewall|Firewall" "bbr|BBR" "geo|Geo files" "speed|Speed test")

# menu_column title entry...: the lines of one group, in the array column
menu_column() {
    column=("|$1"); shift
    local e
    for e in "$@"; do
        MENU_DO+=("${e%%|*}")
        column+=("${#MENU_DO[@]}|${e#*|}")
    done
}

# menu_text cols: everything under the logo, up to the question
menu_text() {
    local cols=$1 wide=0 rule='' i a b column panel login service server
    [[ $cols -ge 74 ]] && wide=1
    for ((i = 0; i < (cols > 95 ? 89 : cols - 6); i++)); do rule+="$ui_thin"; done
    printf '   %s%s%s\n\n' "$dim" "$rule" "$plain"
    MENU_DO=()
    menu_column Panel "${MENU_PANEL[@]}"; panel=("${column[@]}")
    menu_column Login "${MENU_LOGIN[@]}"; login=("${column[@]}")
    menu_column Service "${MENU_SERVICE[@]}"; service=("${column[@]}")
    menu_column Server "${MENU_SERVER[@]}"; server=("${column[@]}")
    if [[ $cols -ge 92 ]]; then
        for ((i = 0; i < ${#service[@]}; i++)); do
            menu_cell "${panel[i]:-|}" 19; menu_cell "${login[i]:-|}" 18; menu_cell "${service[i]:-|}" 17; menu_cell "${server[i]:-|}" 1; echo
        done
    elif [[ $cols -ge 44 ]]; then
        a=("${panel[@]}" "|" "${login[@]}"); b=("${service[@]}" "|" "${server[@]}")
        for ((i = 0; i < ${#b[@]}; i++)); do menu_cell "${a[i]:-|}" $((wide ? 30 : 17)); menu_cell "${b[i]}" 1; echo; done
    else
        for a in "${panel[@]}" "|" "${login[@]}" "|" "${service[@]}" "|" "${server[@]}"; do menu_cell "$a" 1; echo; done
    fi
    menu_cell "|" 1; echo
    menu_cell "0|Exit" 1; echo; echo
}

# ---------- the live part of the menu ----------
# put row column text: adds to out what writes there, if that line is still on the screen
put() { ((($1 - MENU_OFF) >= 1)) && { local s; printf -v s '\033[%d;%dH%s' $(($1 - MENU_OFF)) "$2" "$3"; out+="$s"; }; }

# shine step: a light passes over the ghost from the left. Without a step the
# ghost stands there in grey. The light has the color of the text, so this works
# on dark and on light screens.
shine() {
    local i line out='' at a b grey=$'\033[2m'
    [[ -n "$bold" ]] || return 0 # no colors wanted
    [[ "$TERM" == *256* || -n "$COLORTERM" ]] && grey=$'\033[38;5;245m'
    for ((i = 0; i < ${#ghost[@]}; i++)); do
        line="${ghost[i]}"; a=0; b=0
        if [[ -n "$1" ]]; then
            at=$(($1 - i / 2)); a=$((at - 2)); b=$((at + 3))
            ((a < 0)) && a=0; ((b < 0)) && b=0; ((a > ${#line})) && a=${#line}; ((b > ${#line})) && b=${#line}
        fi
        put $((2 + i)) 4 "$grey${line:0:a}$plain$bold${line:a:b-a}$plain$grey${line:b}$plain"
    done
    printf '\0337%s\0338' "$out"
}

# menu_facts wide cols: what stands beside the logo, and under it on a narrow screen
menu_facts() {
    local now lines i out='' row col=$((8 + w))
    now=$(read_load)
    if ((MENU_TICK % 5 == 0)); then
        [[ -n "$MENU_VERSION" ]] || MENU_VERSION=$(if [[ $1 == 1 ]]; then version_line; else printf 'Shabah %s\nXray %s' "$(panel_version)" "$(core_version)"; fi)
        if [[ $1 == 1 ]]; then MENU_STATE=$(status_line); else MENU_STATE=$(trouble_lines); fi
        row=5
        while IFS= read -r i; do put $row $col "$dim$i$plain"$'\033[K'; ((row++)); done <<<"$MENU_VERSION"
        ((row++))
        for i in 0 1 2; do
            [[ $1 == 1 && $i -gt 0 ]] && break
            put $((row + i)) $col "$(sed -n "$((i + 1))p" <<<"$MENU_STATE")"$'\033[K'
        done
    fi
    mapfile -t lines < <(load_lines "$MENU_LOAD" "$now" $(($1 ? 24 : $2 < 46 ? 10 : 16)))
    MENU_LOAD="$now"
    if [[ $1 == 1 ]]; then row=9; else row=$((MENU_ROWS + 3)); col=4; fi
    for ((i = 0; i < ${#lines[@]}; i++)); do put $((row + i)) $col "${lines[i]}"$'\033[K'; done
    printf '\0337%s\0338' "$out"
    ((MENU_TICK++))
}

# ask_live wide cols: reads the choice while the facts stay fresh, into num.
# 1: the size of the window has changed
ask_live() {
    local key step='' rest=0 wait asked=0 end=$((w + 11)) moved='' tty
    num=''
    tty=$(stty -g 2>/dev/null)
    stty -echo 2>/dev/null
    trap 'stty "$tty" 2>/dev/null; echo; exit 130' INT TERM
    trap 'moved=1' WINCH
    menu_facts "$1" "$2"
    step=-2
    [[ -n "$bold" ]] || step=''
    while :; do
        wait=1
        [[ -n "$step" ]] && wait=0.05
        IFS= read -rsn1 -t "$wait" key; asked=$?
        [[ -n "$moved" ]] && { ask_end; return 1; }
        if [[ $asked == 0 ]]; then
            case "$key" in
            '') break ;;
            [0-9]) [[ ${#num} -lt 3 ]] && { num+="$key"; printf '%s' "$key"; } ;;
            $'\177' | $'\b') [[ -n "$num" ]] && { num="${num%?}"; printf '\b \b'; } ;;
            $'\033') while IFS= read -rsn1 -t 0.01 key; do :; done ;; # an arrow or the like
            esac
            continue
        fi
        [[ $asked -gt 128 ]] || { ask_end; echo; exit 0; } # nobody is there any more
        if [[ -n "$step" ]]; then
            if ((step > end)); then step=''; shine; else shine "$step"; ((step += 1)); fi
            ((step % 20 == 0)) && [[ -n "$step" ]] && menu_facts "$1" "$2"
        else
            menu_facts "$1" "$2"
            ((++rest % 3 == 0)) && [[ -n "$bold" ]] && step=-2
        fi
    done
    ask_end
    echo
}

ask_end() {
    trap - WINCH INT TERM
    stty "$tty" 2>/dev/null
}

show_menu() {
    local LC_ALL cols rows wide i num text ghost name w
    locale -a 2>/dev/null | grep -qix 'c.utf-\?8' && LC_ALL=C.UTF-8 || unset LC_ALL
    while :; do
        cols=$(ui_cols); wide=0; [[ $cols -ge 74 ]] && wide=1
        text=$(menu_text "$cols"; printf .); text="${text%.}"
        menu_text "$cols" >/dev/null # for MENU_DO, which a subshell keeps to itself
        ui_ghost
        MENU_LOAD=''; MENU_TICK=0; MENU_OFF=0
        MENU_ROWS=$((wide ? 12 : 9))
        if [[ $UI_TTY == 0 ]]; then
            if [[ $wide == 1 ]]; then ui_logo "$dim$(version_line)$plain" '' "$(status_line)"; else ui_logo; fi
            printf '%s' "$text"
            read -rp "  ${ui_ask} Your choice: " num || exit 0
            break
        fi
        # the whole menu stands at once; the facts follow a moment later
        printf '\033[H\033[2J\n'
        for ((i = 0; i < MENU_ROWS; i++)); do
            printf '   %s' "${ghost[i]}"
            [[ $i == 1 ]] && printf '    %s%s%s' "$bold" "$name" "$plain"
            echo
        done
        echo
        [[ $wide == 1 ]] || printf '\n\n\n\n\n\n'
        printf '%s  %s Your choice: ' "$text" "$ui_ask"
        # on a low window the top has already moved out
        rows=$(stty size 2>/dev/null </dev/tty | awk '{print $1}'); [[ "$rows" =~ ^[1-9][0-9]*$ ]] || rows=24
        i=$(printf '%s' "$text" | wc -l)
        i=$((i + MENU_ROWS + 3 + (wide ? 0 : 6)))
        MENU_OFF=$((i > rows ? i - rows : 0))
        shine
        ask_live "$wide" "$cols" && break
    done
    unset LC_ALL
    echo

    [[ "$num" == 0 ]] && exit 0
    [[ "$num" =~ ^[0-9]+$ && $num -le ${#MENU_DO[@]} ]] || { LOGE "Choose a number from 0 to ${#MENU_DO[@]}"; return; }
    case "${MENU_DO[num - 1]}" in
    install) check_uninstall && install ;;
    update) check_install && update ;;
    version) check_install && legacy_version ;;
    uninstall) check_install && uninstall ;;
    settings) check_install && check_config && get_uri ;;
    access) check_install && access_menu ;;
    login) check_install && reset_user ;;
    path) check_install && reset_webbasepath ;;
    port) check_install && set_port ;;
    reset) check_install && reset_config ;;
    start) check_install && start ;;
    stop) check_install && ask_first stop "Stop Shabah and Xray? All clients are cut off until you start it again." ;;
    restart) check_install && ask_first restart "Restart Shabah and Xray? All clients are cut off for a few seconds." ;;
    restart-xray) check_install && ask_first restart_xray "Restart Xray? All clients are cut off for a few seconds." ;;
    state) check_install && status ;;
    logs) check_install && show_log ;;
    autostart-on) check_install && enable ;;
    autostart-off) check_install && disable ;;
    ssl) ssl_cert_issue_main ;;
    ssl-cf) ssl_cert_issue_CF ;;
    firewall) firewall_menu ;;
    bbr) bbr_menu ;;
    geo) update_geo ;;
    speed) run_speedtest ;;
    esac
}

if [[ $# -gt 0 ]]; then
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
    "setting") # for what has no entry in the menu; see README
        check_install 0 && /usr/local/shabah/shabah setting "${@:2}"
        ;;
    "cert-off")
        check_install 0 && confirm "Open the panel without HTTPS? Its password then travels unprotected unless you use SSH or a proxy." "n" && /usr/local/shabah/shabah cert -reset >/dev/null && restart 0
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
