package service

import (
	"strings"

	"github.com/alireza0/x-ui/database/model"
)

// title and explanation, English and Persian. The same words go to the page
// and into notifications.
var reachWords = map[string][2][2]string{
	"calm":     {{"No sign of filtering", "Connections get through, and nothing else looks unusual."}, {"نشانه‌ای از فیلترینگ نیست", "اتصال‌ها سالم رد می‌شوند و چیز غیرعادی دیگری هم دیده نمی‌شود."}},
	"learning": {{"Nothing to judge by yet", "As soon as clients connect, this page shows how their connections do."}, {"هنوز چیزی برای قضاوت نیست", "همین که کاربری وصل شود، این صفحه نشان می‌دهد اتصالش سالم می‌ماند یا نه."}},
	"danger":   {{"Several signs at once", ""}, {"چند نشانه هم‌زمان", ""}},

	"frozen":    {{"{net} freezes connections{via}", "They open, then stop after about {n} packets."}, {"{net} اتصال‌ها را{via} یخ می‌زند", "باز می‌شوند، ولی بعد از حدود {n} بسته می‌ایستند."}},
	"mute":      {{"{net} lets connections{via} open, but nothing arrives", "The first message of the app gets lost on the way."}, {"در {net} اتصال{via} باز می‌شود ولی چیزی نمی‌رسد", "اولین پیام برنامه در راه گم می‌شود."}},
	"frozenAll": {{"Connections freeze on every network", "On {n} networks at once. The address of this server may be filtered."}, {"اتصال‌ها روی همه‌ی اپراتورها یخ می‌زنند", "هم‌زمان روی {n} اپراتور. شاید آی‌پی این سرور فیلتر شده باشد."}},
	"doubt":     {{"Some connections{via} on {net} stop halfway", "Too few to be sure. Bad reception looks the same."}, {"بعضی اتصال‌های {net}{via} نیمه‌راه می‌ایستند", "برای مطمئن شدن کم است. آنتن ضعیف هم همین شکلی است."}},
	"connsOK":   {{"Connections get through", "On {n} of {m} networks during the last 20 minutes."}, {"اتصال‌ها سالم رد می‌شوند", "روی {n} اپراتور از {m} تا، در ۲۰ دقیقه‌ی گذشته."}},
	"connsNone": {{"Nobody connected lately", "That means nothing by itself."}, {"تازگی کسی وصل نشده", "این به تنهایی معنی خاصی ندارد."}},

	"doorIran": {{"Somebody in Iran examines this server", "{n} addresses knew the name it hides behind, but had no key."}, {"کسی از داخل ایران دارد سرور را وارسی می‌کند", "{n} آدرس اسمی را که سرور پشتش پنهان است می‌دانستند، ولی کلید نداشتند."}},
	"doorOne":  {{"A stranger from Iran at the door", "It knew the name the server hides behind, but had no key."}, {"یک غریبه از ایران در زده", "اسمی را که سرور پشتش پنهان است می‌دانست، ولی کلید نداشت."}},
	"doorHome": {{"Somebody tried without a valid key", "From a network your clients use, so probably an old config."}, {"کسی بدون کلید درست امتحان کرده", "از اپراتوری که کاربرهای شما هم دارند؛ احتمالاً کانفیگ قدیمی است."}},
	"doorAway": {{"Many strangers from abroad", "{n} addresses knew the name the server hides behind. Usually research scanners."}, {"غریبه‌های زیادی از خارج", "{n} آدرس اسم پشت سرور را می‌دانستند. معمولاً اسکنرهای تحقیقاتی‌اند."}},
	"doorOK":   {{"Only the usual scanners at the door", "{n} addresses in 24 hours, none of them from Iran with the right name."}, {"فقط اسکنرهای معمولی در زده‌اند", "{n} آدرس در ۲۴ ساعت، هیچ‌کدام از ایران با اسم درست نبوده."}},
	"doorNone": {{"Nobody at the door", "No connection without a valid key in 24 hours."}, {"کسی پشت در نیست", "در ۲۴ ساعت گذشته هیچ اتصالی بدون کلید درست نبوده."}},
	"doorDeaf": {{"Knocks are not heard", "The panel knocked itself, but Xray did not report it. Restart Xray, and it tries again."}, {"صدای در شنیده نمی‌شود", "پنل خودش در زد ولی Xray خبر نداد. Xray را یک بار ری‌استارت کنید تا دوباره امتحان شود."}},
	"doorOff":  {{"Nobody watches the door", "This works with REALITY inbounds, when Xray writes its log for the panel."}, {"کسی پشت در را نمی‌پاید", "این بخش با اینباند REALITY کار می‌کند، وقتی لاگ Xray در اختیار پنل باشد."}},

	"v6Gone":     {{"Iran's IPv6 routes are disappearing", "{n} of {m} address blocks are gone. In January 2026 this happened hours before the cut."}, {"مسیرهای IPv6 ایران دارند ناپدید می‌شوند", "{n} بلوک از {m} تا رفته. در دی ۱۴۰۴ این اتفاق چند ساعت قبل از قطعی افتاد."}},
	"v4Gone":     {{"Iran's routes are disappearing", "{n} of {m} large address blocks cannot be reached from anywhere. This is what a cut looks like."}, {"مسیرهای ایران دارند ناپدید می‌شوند", "{n} بلوک بزرگ از {m} تا از هیچ جای دنیا پیدا نمی‌شوند. قطعی همین شکلی است."}},
	"v6GoneOld":  {{"Iran's IPv6 routes are still gone", "{n} of {m} address blocks, for more than three days."}, {"مسیرهای IPv6 ایران هنوز برنگشته‌اند", "{n} بلوک از {m} تا، بیشتر از سه روز است."}},
	"v4GoneOld":  {{"Some of Iran's routes are still gone", "{n} of {m} address blocks, for more than three days."}, {"بخشی از مسیرهای ایران هنوز برنگشته‌اند", "{n} بلوک از {m} تا، بیشتر از سه روز است."}},
	"routesOK":   {{"The world finds its way to Iran", "{n} large address blocks are checked in turn."}, {"راه رسیدن به ایران سر جایش است", "{n} بلوک بزرگ آدرس نوبتی چک می‌شوند."}},
	"routesNone": {{"No answer about the routes yet", "RIPE is asked every few minutes."}, {"هنوز خبری از مسیرها نرسیده", "هر چند دقیقه از RIPE پرسیده می‌شود."}},
	"routesOff":  {{"Routes are not checked", "This starts once a client or a server of yours is in Iran."}, {"مسیرها چک نمی‌شوند", "وقتی کاربر یا سروری در ایران داشته باشید شروع می‌شود."}},

	"wayCut":        {{"The way abroad is closing{from}", "{n} of {m} addresses that used to answer do not any more."}, {"راه خارج{from} دارد بسته می‌شود", "{n} آدرس از {m} تایی که جواب می‌دادند، دیگر جواب نمی‌دهند."}},
	"wayFroze":      {{"Downloads from abroad freeze{from}", "{n} of {m} test files begin and then stop."}, {"دانلود از خارج{from} یخ می‌زند", "{n} فایل آزمایشی از {m} تا شروع می‌شوند و بعد می‌ایستند."}},
	"waySome":       {{"An address abroad stopped answering{from}", "{n} of {m}. One alone can have its own trouble."}, {"یک آدرس خارجی{from} دیگر جواب نمی‌دهد", "{n} تا از {m}. یکی به تنهایی شاید مشکل خودش باشد."}},
	"wayFrozeOne":   {{"A download from abroad froze{from}", "{n} of {m} test files."}, {"یک دانلود از خارج{from} یخ زد", "{n} فایل آزمایشی از {m} تا."}},
	"wayOwn":        {{"The server in Iran has no internet at all{from}", "Sites inside Iran do not answer either, so it is probably its own trouble."}, {"سرور داخل ایران{from} کلاً اینترنت ندارد", "سایت‌های داخلی هم جواب نمی‌دهند؛ احتمالاً مشکل خود سرور است."}},
	"waySilent":     {{"The server in Iran went silent{from}", "No report for several minutes. It may be off, or cut off."}, {"سرور داخل ایران{from} ساکت شده", "چند دقیقه است گزارشی نمی‌دهد. یا خاموش است یا راهش بسته شده."}},
	"wayMany":       {{"Servers in Iran lose the way abroad", "{n} of {m} at the same time, so it is not the trouble of one of them."}, {"سرورهای داخل ایران راه خارج را از دست می‌دهند", "{n} سرور از {m} تا هم‌زمان؛ پس مشکل یکی از آن‌ها نیست."}},
	"wayManySilent": {{"Servers in Iran went silent", "{n} of {m} at the same time. Either Iran is cut off, or this server has network trouble of its own."}, {"سرورهای داخل ایران ساکت شده‌اند", "{n} سرور از {m} تا هم‌زمان. یا ایران قطع شده، یا شبکه‌ی همین سرور مشکل دارد."}},
	"wayAllOK":      {{"The way abroad is open from Iran", "All {n} servers there try public addresses every minute."}, {"راه خارج از داخل ایران باز است", "هر {n} سرور داخل ایران هر دقیقه چند آدرس عمومی را امتحان می‌کنند."}},
	"wayNever":      {{"No test address answers{from}", "They never did since the watching began, so this says nothing about today."}, {"هیچ آدرس آزمایشی{from} جواب نمی‌دهد", "از وقتی پاییدن شروع شده همین بوده؛ پس چیزی از امروز نمی‌گوید."}},
	"wayOK":         {{"The way abroad is open from Iran", "Public addresses are tried every minute."}, {"راه خارج از داخل ایران باز است", "هر دقیقه چند آدرس عمومی امتحان می‌شود."}},
	"wayOff":        {{"No server looks from inside", "Join a server in Iran under Servers, and it tests the way abroad."}, {"سروری از داخل نگاه نمی‌کند", "اگر سروری در ایران را در بخش سرورها وصل کنید، راه خارج را امتحان می‌کند."}},
}

var netNamesFa = map[string]string{
	"197207": "همراه اول", "44244": "ایرانسل", "57218": "رایتل", "58224": "مخابرات", "12880": "مخابرات", "31549": "شاتل", "43754": "آسیاتک",
	"16322": "پارس‌آنلاین", "50810": "مبین‌نت", "42337": "رسپینا", "56402": "های‌وب", "49100": "پیشگامان", "39501": "صبانت", "25124": "داتک",
	"49666": "شرکت زیرساخت", "48159": "شرکت زیرساخت",
}

func isFa(lang string) bool { return strings.HasPrefix(lang, "fa") }

func netName(lang, asn string, nets map[string]model.ReachNet) string {
	if isFa(lang) && netNamesFa[asn] != "" {
		return netNamesFa[asn]
	}
	if n := operatorNames[asn]; n != "" {
		return n
	}
	if n := nets[asn].Name; n != "" {
		return n
	}
	if asn == "" {
		return ""
	}
	return "AS" + asn
}

var persianDigits = strings.NewReplacer("0", "۰", "1", "۱", "2", "۲", "3", "۳", "4", "۴", "5", "۵", "6", "۶", "7", "۷", "8", "۸", "9", "۹")

func reachText(lang string, f Finding, nets map[string]model.ReachNet) (title, text string) {
	i, via, from := 0, " through ", " (seen from "
	end := ")"
	if isFa(lang) {
		i, via, from, end = 1, " از راه ", " (از دید ", ")"
	}
	w := reachWords[f.Code][i]
	server := f.Args["server"]
	if server == "" {
		via, from = "", ""
	} else {
		via, from = via+server, from+server+end
	}
	n, m := f.Args["n"], f.Args["m"]
	if i == 1 {
		n, m = persianDigits.Replace(n), persianDigits.Replace(m)
	}
	r := strings.NewReplacer("{net}", netName(lang, f.Args["net"], nets), "{via}", via, "{from}", from, "{n}", n, "{m}", m)
	title, text = r.Replace(w[0]), r.Replace(w[1])
	if k := f.Args["fine"]; k != "" {
		text += [2]string{" The way is open from the other servers there (" + k + ").", " از بقیه‌ی سرورهای داخل ایران (" + persianDigits.Replace(k) + " تا) راه باز است."}[i]
	}
	return title, text
}
