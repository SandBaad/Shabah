package service

// What a device calls itself. Apps say it in two places: the x-device-* headers
// (Happ, v2RayTun, INCY, PassWall2 and others) and the User-Agent, which every
// app writes in its own way.

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/database/model"
)

func describeDevice(r DeviceRequest) model.PersonDevice {
	ua := clean(r.UserAgent, 200)
	said := parseUserAgent(ua)
	d := model.PersonDevice{UserAgent: ua, OS: said.os, OSVersion: said.osVersion, Model: said.model, App: said.app}
	if v := plain(r.OS, 40); v != "" {
		if os := osNamed(v); os != "" && os != "Apple" {
			v = os
		}
		if !strings.EqualFold(v, d.OS) {
			d.OSVersion = ""
		}
		if d.OS = v; d.OSVersion == "" {
			d.OSVersion = osVersion(d.OS, plain(r.OS, 40))
		}
	}
	if v := plain(r.OSVersion, 40); v != "" {
		d.OSVersion = v
		if n := osVersion(d.OS, v); n != "" {
			d.OSVersion = n
		}
	}
	if v := plain(r.Model, 80); v != "" {
		d.Model = v
	}
	d.Model = modelName(d.Model, d.OS)
	if d.OS == "" {
		switch {
		case strings.HasPrefix(d.Model, "iPhone"), strings.HasPrefix(d.Model, "iPad"):
			d.OS = "iOS"
		case strings.HasPrefix(d.Model, "Mac"), strings.HasPrefix(d.Model, "iMac"):
			d.OS = "macOS"
		}
	}
	// a library's name says nothing about the app
	if c := plain(r.Client, 30); c != "" && (d.App == "" || uaLibrary.MatchString(d.App)) {
		d.App = appNamed(c)
	}
	if v := plain(r.AppVersion, 30); v != "" && !strings.Contains(d.App, v) {
		d.App = strings.TrimSpace(uaVersion.ReplaceAllString(d.App, "") + " " + v)
	}
	if id := strings.TrimSpace(r.HWID); len(id) >= 6 && len(id) <= 512 {
		d.Exact = true
		d.Key = digest("hwid", id)
	} else {
		// without an id, one app on one kind of device counts as one
		d.Key = digest("app", uaVersion.ReplaceAllString(d.App, ""), d.OS, d.Model)
	}
	return d
}

// formerKeys are those a device without an id had while its name was read in
// another way, so that it stays one entry, and blocked if it was.
func formerKeys(r DeviceRequest, d model.PersonDevice) []string {
	name, _, _ := strings.Cut(d.UserAgent, "/")
	name, _, _ = strings.Cut(name, " ")
	app, _, _ := strings.Cut(d.App, " ")
	var out []string
	for _, n := range []string{name, app} {
		for _, os := range []string{d.OS, clean(r.OS, 40), "", "Apple", "iOS"} {
			if (os == "Apple" || os == "iOS") && d.OS != "iOS" && d.OS != "iPadOS" {
				continue
			}
			for _, m := range []string{d.Model, clean(r.Model, 80), ""} {
				out = append(out, digest("app", n, os, m))
			}
		}
	}
	return out
}

// plain is a header's value without the ways of saying nothing.
func plain(v string, n int) string {
	if strings.Contains(v, "%") {
		if u, err := url.PathUnescape(v); err == nil {
			v = u
		}
	}
	v = clean(v, n)
	switch strings.ToLower(v) {
	case "null", "nil", "none", "undefined", "unknown", "n/a", "-", "generic":
		return ""
	}
	return v
}

var (
	uaVersion  = regexp.MustCompile(` v?\d\S*$`)
	uaLibrary  = regexp.MustCompile(`(?i)^(okhttp|dart|cfnetwork|go-http-client|ktor|axios|dalvik|alamofire)\b`)
	uaNumber   = regexp.MustCompile(`^v?(\d[\w.+-]*)`)
	uaSpaced   = regexp.MustCompile(`^(\D*?) v?(\d[\w.+-]*)`)
	uaBrowser  = regexp.MustCompile(`(Edg|OPR|SamsungBrowser|Firefox|FxiOS|CriOS|Chrome|Version)/(\d+)`)
	uaDarwin   = regexp.MustCompile(`(?i)darwin/(\d+)`)
	uaApple    = regexp.MustCompile(`\b(?:iPhone|iPad|iPod|MacBookPro|MacBookAir|MacBook|Macmini|MacPro|iMac|Mac|AppleTV)\d+,\d+\b`)
	uaLocale   = regexp.MustCompile(`^[a-z]{2}([-_][A-Za-z]{2,4})?$`)
	uaBrackets = regexp.MustCompile(`\(([^()]*(?:\([^()]*\)[^()]*)*)\)`)

	osWords = []struct {
		re *regexp.Regexp
		os string
	}{
		{regexp.MustCompile(`openwrt|immortalwrt|\bpasswall`), "OpenWrt"},
		{regexp.MustCompile(`harmony`), "HarmonyOS"},
		{regexp.MustCompile(`android`), "Android"},
		{regexp.MustCompile(`\bipados|\bipad`), "iPadOS"},
		{regexp.MustCompile(`iphone|\bios\b|\bios[ /_]?\d`), "iOS"},
		{regexp.MustCompile(`\btvos|\bapple ?tv`), "tvOS"},
		{regexp.MustCompile(`windows|\bwin(32|64|_|\b)`), "Windows"},
		{regexp.MustCompile(`mac ?os|macintosh|\bmac\b|\bosx\b`), "macOS"},
		{regexp.MustCompile(`darwin`), "Apple"},
		{regexp.MustCompile(`linux|ubuntu|debian|fedora|\barch\b`), "Linux"},
	}
	osNumber = map[string]*regexp.Regexp{
		// not the number in "Happ/4.6.0/Android/179032", which is the app's
		"Android":   regexp.MustCompile(`(?i)(?:^|[ ;(,])android[ -]?(\d{1,2}(?:\.\d+)*)(?:\D|$)`),
		"HarmonyOS": regexp.MustCompile(`(?i)harmony(?:os)?[ -]?(\d{1,2}(?:\.\d+)*)`),
		"iOS":       regexp.MustCompile(`(?i)(?:iphone os|(?:^|[ ;(,])ios) ?(\d{1,2}(?:[._]\d+)*)`),
		"iPadOS":    regexp.MustCompile(`(?i)(?:cpu os|(?:^|[ ;(,])(?:ipad|i)os) ?(\d{1,2}(?:[._]\d+)*)`),
		"macOS":     regexp.MustCompile(`(?i)macos ?(\d{1,2}(?:\.\d+)*)`),
		"OpenWrt":   regexp.MustCompile(`(?i)openwrt ?(\d+(?:\.\d+)*)`),
		"Windows":   regexp.MustCompile(`(?i)windows ?(\d+(?:\.\d+)*)`),
	}
	bareNumber = regexp.MustCompile(`^(\d+(?:[._]\d+)*)`)
)

// The systems of apps that exist on one only and do not name it, and the names
// apps go by where the User-Agent has another.
var (
	appOS = map[string]string{
		"v2rayng": "Android", "nekobox": "Android", "sfa": "Android", "clashmetaforandroid": "Android", "cmfa": "Android", "surfboard": "Android",
		"matsuri": "Android", "sagernet": "Android", "exclave": "Android", "husi": "Android", "mahsang": "Android",
		"streisand": "iOS", "shadowrocket": "iOS", "sfi": "iOS", "foxray": "iOS", "v2box": "", "quantumult x": "iOS", "loon": "iOS", "stash": "iOS", "egern": "iOS", "potatso": "iOS",
		"sfm": "macOS", "clashx": "macOS", "clashx pro": "macOS", "clashx meta": "macOS", "v2rayu": "macOS", "sft": "tvOS", "v2rayn": "Windows",
	}
	appNames = map[string]string{
		"hiddifynext": "Hiddify", "v2raytun": "v2RayTun", "passwall2": "PassWall2", "passwall": "PassWall", "happ": "Happ", "incy": "INCY", "karing": "Karing", "streisand": "Streisand",
		"sfa": "sing-box", "sfi": "sing-box", "sfm": "sing-box", "sft": "sing-box", "clashmetaforandroid": "Clash Meta", "cmfa": "Clash Meta", "clash.meta": "Clash Meta", "clash-meta": "Clash Meta",
		"clash-verge": "Clash Verge", "clash-verge-rev": "Clash Verge", "clashforwindows": "Clash for Windows", "mihomo.party": "Mihomo Party", "mihomo-party": "Mihomo Party", "koala-clash": "Koala Clash", "prizrak-box": "Prizrak-Box", "clash-mi": "Clash Mi", "clashmi": "Clash Mi", "flclash": "FlClash", "flclashx": "FlClashX",
	}
)

func appNamed(name string) string {
	if n, ok := appNames[strings.ToLower(name)]; ok {
		return n
	}
	return name
}

func osNamed(text string) string {
	low := strings.ToLower(text)
	for _, w := range osWords {
		if w.re.MatchString(low) {
			return w.os
		}
	}
	return ""
}

func osVersion(os, text string) string {
	v := ""
	if re := osNumber[os]; re != nil {
		if m := re.FindStringSubmatch(text); m != nil {
			v = m[1]
		}
	}
	if m := bareNumber.FindStringSubmatch(text); v == "" && m != nil {
		v = m[1]
	}
	if os == "Windows" { // 11_10.0.26100 and 10.0.26100 are both Windows 11
		v, _, _ = strings.Cut(v, "_")
		if b, ok := strings.CutPrefix(v, "10.0."); ok {
			b, _, _ = strings.Cut(b, ".")
			if n, _ := strconv.Atoi(b); n >= 22000 {
				return "11"
			}
			return "10"
		}
	}
	return strings.ReplaceAll(v, "_", ".")
}

type uaSays struct{ app, os, osVersion, model string }

func parseUserAgent(ua string) (s uaSays) {
	if strings.Contains(ua, "%20") {
		ua = strings.ReplaceAll(ua, "%20", " ")
	}
	// PassWall on OpenWrt routers asks as v2rayN unless told otherwise, with a
	// version v2rayN itself never had
	if low := strings.ToLower(ua); low == "v2rayn/9.99" || low == "clash.meta/v9.99.99" {
		return uaSays{app: "PassWall", os: "OpenWrt"}
	}
	s.os = osNamed(ua)
	s.model = uaModel(ua)
	if strings.HasPrefix(ua, "Mozilla/") {
		s.app = "Browser"
		all := uaBrowser.FindAllStringSubmatch(ua, -1)
		for i, m := range all {
			if m[1] == "Chrome" && i < len(all)-1 { // Edge and Opera call themselves Chrome first
				continue
			}
			names := map[string]string{"Edg": "Edge", "OPR": "Opera", "SamsungBrowser": "Samsung Internet", "FxiOS": "Firefox", "CriOS": "Chrome", "Version": "Safari"}
			s.app = m[1]
			if n, ok := names[m[1]]; ok {
				s.app = n
			}
			s.app += " " + m[2]
			break
		}
		if s.os != "Windows" && s.os != "macOS" { // browsers no longer tell those two
			s.osVersion = osVersion(s.os, ua)
			if osNumber[s.os] == nil {
				s.osVersion = ""
			}
		}
		return s
	}

	head := ua
	if i := strings.IndexAny(head, "(;,"); i > 0 {
		head = head[:i]
	}
	parts := strings.Split(strings.TrimSpace(head), "/")
	name, version := strings.TrimSpace(parts[0]), ""
	if m := uaSpaced.FindStringSubmatch(name); m != nil {
		name, version = m[1], m[2]
	}
	for _, p := range parts[1:] {
		if version != "" {
			break
		}
		w, _, _ := strings.Cut(strings.TrimSpace(p), " ")
		if m := uaNumber.FindStringSubmatch(w); m != nil {
			version = truncateRunes(m[1], 20)
		} else if osNamed(w) == "" {
			break
		}
	}
	// "Surge iOS" is Surge
	if i := strings.LastIndexByte(name, ' '); i > 0 && osNamed(name[i+1:]) != "" {
		name = name[:i]
	}
	key := strings.ToLower(name)
	if home, ok := appOS[key]; ok && (s.os == "" || s.os == "Apple") {
		if s.os == "Apple" && (home == "" || home == "Android" || home == "Windows") {
			home = "iOS"
			if key == "v2rayn" {
				home = "macOS"
			}
		}
		s.os = home
	}
	if m := uaDarwin.FindStringSubmatch(ua); m != nil && (s.os == "iOS" || s.os == "iPadOS") {
		s.osVersion = darwinIOS(m[1])
	}
	if osNumber[s.os] != nil {
		if m := osNumber[s.os].FindStringSubmatch(ua); m != nil {
			s.osVersion = osVersion(s.os, ua)
		}
	}
	s.app = truncateRunes(strings.TrimSpace(appNamed(name)+" "+version), 40)
	return s
}

// darwinIOS turns the number of the kernel into that of iOS.
func darwinIOS(major string) string {
	n, _ := strconv.Atoi(major)
	switch {
	case n >= 17 && n <= 24:
		return strconv.Itoa(n - 6)
	case n == 25:
		return "26"
	case n >= 27:
		return major
	}
	return ""
}

// uaModel finds "SM-S918B" in "(Linux; Android 14; SM-S918B Build/UP1A)" and
// "iPhone14,2" or "iPhone 14 Pro" wherever they are.
func uaModel(ua string) string {
	if m := uaApple.FindString(ua); m != "" {
		return m
	}
	for _, b := range uaBrackets.FindAllStringSubmatch(ua, -1) {
		after := false
		for _, t := range strings.Split(b[1], ";") {
			t, _, _ = strings.Cut(strings.TrimSpace(t), " Build/")
			low := strings.ToLower(t)
			switch {
			case strings.HasPrefix(low, "android"):
				after = true
			case (strings.HasPrefix(low, "iphone ") || strings.HasPrefix(low, "ipad ")) && !strings.Contains(low, "os"):
				return t
			case after && len(t) > 1 && low != "wv" && low != "mobile" && low != "tablet" && !uaLocale.MatchString(t) && !strings.Contains(t, ":"):
				return t
			}
		}
	}
	return ""
}

var (
	modelArch   = regexp.MustCompile(`(?i)[_ ](x86_64|amd64|arm64|aarch64|x86|i[36]86)$`)
	modelXiaomi = regexp.MustCompile(`^(M20\d\d[A-Z]\w+|2[1-9](0[1-9]|1[0-2]|[1-9ABC])\w{2,6}[A-Z]\w?)$`)
)

// modelName makes "samsung samsung SM-S918B" readable and gives the hardware
// names of Apple their own.
func modelName(m, os string) string {
	m = strings.Join(strings.Fields(m), " ")
	if os == "Windows" || os == "macOS" || os == "Linux" { // Happ adds it to the computer's name
		m = modelArch.ReplaceAllString(m, "")
	}
	if n, ok := appleModels[m]; ok {
		return n
	}
	if uaApple.FindString(m) == m && m != "" { // one that is not in the list yet
		return strings.TrimRight(m, "0123456789,")
	}
	low := strings.ToLower(m)
	for _, a := range []string{"iPhone", "iPad"} {
		if strings.HasPrefix(low, strings.ToLower(a)) {
			return a + m[len(a):]
		}
	}
	if f := strings.SplitN(m, " ", 3); len(f) > 1 && strings.EqualFold(f[0], f[1]) {
		m = strings.Join(f[1:], " ")
	}
	switch {
	case strings.HasPrefix(m, "SM-"):
		m = "Samsung " + m
	case modelXiaomi.MatchString(m) && (os == "Android" || os == "HarmonyOS"):
		m = "Xiaomi " + m
	}
	if w, rest, _ := strings.Cut(m, " "); rest != "" && w == strings.ToLower(w) && w[0] >= 'a' && w[0] <= 'z' {
		m = strings.ToUpper(w[:1]) + w[1:] + " " + rest // samsung, xiaomi
	}
	return m
}

// Apple's apps report the hardware name.
var appleModels = map[string]string{
	"iPhone9,1": "iPhone 7", "iPhone9,3": "iPhone 7", "iPhone9,2": "iPhone 7 Plus", "iPhone9,4": "iPhone 7 Plus",
	"iPhone10,1": "iPhone 8", "iPhone10,4": "iPhone 8", "iPhone10,2": "iPhone 8 Plus", "iPhone10,5": "iPhone 8 Plus", "iPhone10,3": "iPhone X", "iPhone10,6": "iPhone X",
	"iPhone11,2": "iPhone XS", "iPhone11,4": "iPhone XS Max", "iPhone11,6": "iPhone XS Max", "iPhone11,8": "iPhone XR",
	"iPhone12,1": "iPhone 11", "iPhone12,3": "iPhone 11 Pro", "iPhone12,5": "iPhone 11 Pro Max", "iPhone12,8": "iPhone SE (2nd gen)",
	"iPhone13,1": "iPhone 12 mini", "iPhone13,2": "iPhone 12", "iPhone13,3": "iPhone 12 Pro", "iPhone13,4": "iPhone 12 Pro Max",
	"iPhone14,2": "iPhone 13 Pro", "iPhone14,3": "iPhone 13 Pro Max", "iPhone14,4": "iPhone 13 mini", "iPhone14,5": "iPhone 13", "iPhone14,6": "iPhone SE (3rd gen)",
	"iPhone14,7": "iPhone 14", "iPhone14,8": "iPhone 14 Plus", "iPhone15,2": "iPhone 14 Pro", "iPhone15,3": "iPhone 14 Pro Max",
	"iPhone15,4": "iPhone 15", "iPhone15,5": "iPhone 15 Plus", "iPhone16,1": "iPhone 15 Pro", "iPhone16,2": "iPhone 15 Pro Max",
	"iPhone17,1": "iPhone 16 Pro", "iPhone17,2": "iPhone 16 Pro Max", "iPhone17,3": "iPhone 16", "iPhone17,4": "iPhone 16 Plus", "iPhone17,5": "iPhone 16e",
	"iPhone18,1": "iPhone 17 Pro", "iPhone18,2": "iPhone 17 Pro Max", "iPhone18,3": "iPhone 17", "iPhone18,4": "iPhone Air", "iPhone18,5": "iPhone 17e",
	"iPhone19,2": "iPhone 18 Pro", "iPhone19,3": "iPhone 18 Pro Max", "iPhone19,7": "iPhone 18 Pro Max",
	"iPad7,5": "iPad (6th gen)", "iPad7,6": "iPad (6th gen)", "iPad7,11": "iPad (7th gen)", "iPad7,12": "iPad (7th gen)",
	"iPad8,1": "iPad Pro 11", "iPad8,2": "iPad Pro 11", "iPad8,3": "iPad Pro 11", "iPad8,4": "iPad Pro 11", "iPad8,9": "iPad Pro 11", "iPad8,10": "iPad Pro 11",
	"iPad8,5": "iPad Pro 12.9", "iPad8,6": "iPad Pro 12.9", "iPad8,7": "iPad Pro 12.9", "iPad8,8": "iPad Pro 12.9", "iPad8,11": "iPad Pro 12.9", "iPad8,12": "iPad Pro 12.9",
	"iPad11,1": "iPad mini (5th gen)", "iPad11,2": "iPad mini (5th gen)", "iPad11,3": "iPad Air (3rd gen)", "iPad11,4": "iPad Air (3rd gen)", "iPad11,6": "iPad (8th gen)", "iPad11,7": "iPad (8th gen)",
	"iPad12,1": "iPad (9th gen)", "iPad12,2": "iPad (9th gen)", "iPad13,1": "iPad Air (4th gen)", "iPad13,2": "iPad Air (4th gen)",
	"iPad13,4": "iPad Pro 11", "iPad13,5": "iPad Pro 11", "iPad13,6": "iPad Pro 11", "iPad13,7": "iPad Pro 11", "iPad13,8": "iPad Pro 12.9", "iPad13,9": "iPad Pro 12.9", "iPad13,10": "iPad Pro 12.9", "iPad13,11": "iPad Pro 12.9",
	"iPad13,16": "iPad Air (5th gen)", "iPad13,17": "iPad Air (5th gen)", "iPad13,18": "iPad (10th gen)", "iPad13,19": "iPad (10th gen)",
	"iPad14,1": "iPad mini (6th gen)", "iPad14,2": "iPad mini (6th gen)", "iPad14,3": "iPad Pro 11", "iPad14,4": "iPad Pro 11", "iPad14,5": "iPad Pro 12.9", "iPad14,6": "iPad Pro 12.9",
	"iPad14,8": "iPad Air 11", "iPad14,9": "iPad Air 11", "iPad14,10": "iPad Air 13", "iPad14,11": "iPad Air 13", "iPad15,3": "iPad Air 11", "iPad15,4": "iPad Air 11", "iPad15,5": "iPad Air 13", "iPad15,6": "iPad Air 13",
	"iPad15,7": "iPad (A16)", "iPad15,8": "iPad (A16)", "iPad16,1": "iPad mini (A17 Pro)", "iPad16,2": "iPad mini (A17 Pro)", "iPad16,3": "iPad Pro 11", "iPad16,4": "iPad Pro 11", "iPad16,5": "iPad Pro 13", "iPad16,6": "iPad Pro 13",
}
