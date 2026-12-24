// Small drawing helpers shared by the Overview and Servers pages.
const SbDraw = {
    // a round axis maximum: 1, 2 or 5 times a power of ten (in the unit shown)
    niceMax(v) {
        if (!(v > 0)) return 1;
        const p = Math.pow(10, Math.floor(Math.log10(v)));
        for (const m of [1, 2, 4, 5, 10]) if (v <= m * p) return m * p;
        return 10 * p;
    },
    // samples are round trips in 0.1 ms, -1 = lost. Returns the pieces of the
    // line between losses and where the losses are, in a 100 x 40 box.
    trace(samples, slots = 60) {
        const s = (samples || []).slice(-slots);
        const good = s.filter(v => v >= 0);
        const lo = good.length ? Math.min(...good) : 0, hi = good.length ? Math.max(...good) : 1;
        const span = Math.max(hi - lo, 200, hi * 0.25), mid = (hi + lo) / 2;
        const x = i => 100 * (slots - s.length + i) / (slots - 1);
        const y = v => 20 - (v - mid) / span * 30;
        let d = '', pen = false;
        const lost = [];
        s.forEach((v, i) => {
            if (v < 0) { lost.push(x(i)); pen = false; return; }
            d += (pen ? ' L' : ' M') + x(i).toFixed(2) + ' ' + y(v).toFixed(2);
            pen = true;
        });
        return { d: d.trim(), lost };
    },
    // a connector with two bends between two heights
    wire(a, b, w = 100) {
        return a === b ? `M0 ${a} L${w} ${b}` : `M0 ${a} L${w * .22} ${a} L${w * .78} ${b} L${w} ${b}`;
    },
};

// Values the panel makes up itself. They look like what an ordinary site has,
// and carry enough randomness that nobody can guess them.
const SmartGen = {
    pick(list) { return list[this.int(list.length)]; },
    int(n) {
        // no bias: values above the last full multiple are drawn again
        const a = new Uint32Array(1), top = Math.floor(0x100000000 / n) * n;
        do crypto.getRandomValues(a); while (a[0] >= top);
        return a[0] % n;
    },
    token(n, set = 'abcdefghijklmnopqrstuvwxyz0123456789') { let s = ''; while (s.length < n) s += set[this.int(set.length)]; return s; },
    hex(n) { return this.token(n, '0123456789abcdef'); },
    // WebSocket and HTTPUpgrade: a long-lived connection of a web app
    live() {
        const v = 'v' + (1 + this.int(4)), t = this.token(14);
        return this.pick([`/api/${v}/events/${t}`, `/api/${v}/stream/${t}`, `/realtime/${v}/${t}`, `/live/${this.pick(['chat', 'feed', 'updates'])}/${t}`, `/notifications/${v}/${t}`]);
    },
    // XHTTP: many requests below one folder, like media or build files
    folder() {
        const t = this.token(14);
        return this.pick([`/assets/${t}`, `/static/media/${t}`, `/cdn/${this.pick(['img', 'video', 'pkg'])}/${t}`, `/files/${2023 + this.int(4)}/${t}`, `/api/v${1 + this.int(4)}/upload/${t}`]);
    },
    // gRPC service names are package.Service
    service() {
        return `${this.pick(['cloud', 'app', 'edge', 'core'])}.${this.pick(['a', 'n', 's', 't'])}${this.token(9)}.${this.pick(['sync', 'media', 'metrics', 'account', 'search'])}.v${1 + this.int(3)}.${this.pick(['Sync', 'Stream', 'Event', 'Session', 'Index'])}Service`;
    },
    // short ids of different, long lengths and never an empty one, which
    // would let in clients that do not know any
    shortIdList(n = 6) { return Array.from({ length: n }, () => this.hex([8, 10, 12, 14, 16][this.int(5)])); },
    shortIds() { return this.shortIdList().join(','); },
    // where the spider starts on the target: its own pages if a scan read
    // them, else paths nearly every site answers
    sitePaths: [],
    spider() { return this.pick(this.sitePaths.length ? this.sitePaths : ['/', '/about', '/contact', '/news', '/en/', '/support', '/products', '/privacy', '/robots.txt', '/sitemap.xml', '/favicon.ico']); },
    subId() { return this.token(16); },
    password() { return this.token(18); },
    uuid() { const h = this.hex(32).split(''); h[12] = '4'; h[16] = '89ab'[parseInt(h[16], 16) & 3]; return h.join('').replace(/^(.{8})(.{4})(.{4})(.{4})/, '$1-$2-$3-$4-'); },
    // folders of the panel and the subscription: nothing to recognise
    secret() { return '/' + this.token(18) + '/'; },
};

// how many people there are and how many of them are online; one person may have several configs
function countPeople(people, onlines) {
    const live = new Set((onlines || []).map(u => u.email));
    return { total: (people || []).length, online: (people || []).filter(p => (p.configs || []).some(c => live.has(c.email))).length };
}

// shows a page once its first answers are in, so it never flashes empty values
function firstPaint(app, ...answers) {
    return Promise.race([Promise.all(answers).catch(() => {}), PromiseUtil.sleep(4000)]).then(() => { app.ready = true; });
}

// what is moving right now: [up, down] in bytes per second, or nothing
Vue.component('sb-speed', {
    props: ['rate'],
    template: '<span v-if="rate" class="sb-speed"><span><i>↓</i>{{ text(rate[1]) }}</span><span><i>↑</i>{{ text(rate[0]) }}</span></span>',
    methods: { text(v) { const s = sizeFormat(v || 0).split(' '), n = parseFloat(s[0]); return (n >= 100 ? Math.round(n) : n >= 10 ? n.toFixed(1) : +n.toFixed(2)) + ' ' + (s[1] || 'B') + '/s'; } },
});

// Changing to another page must not feel stuck on a slow network: the tapped tab
// is marked at once, and the pages of the menu are fetched ahead, one after the
// other, once this page is done. The browser keeps them until the panel changes.
function leaveQuickly() {
    const menus = '.sb-nav a, .sb-tabs a, .sb-more a', root = document.documentElement;
    let given = 0;
    document.addEventListener('click', e => {
        const a = e.target.closest && e.target.closest(menus);
        if (!a || e.defaultPrevented || e.button || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
        const to = a.pathname;
        if (to === location.pathname) return;
        document.querySelectorAll(menus + ', .sb-tabs button').forEach(x => {
            x.dataset.was = x.classList.contains('is-active') ? '1' : '';
            x.classList.toggle('is-active', x.tagName === 'A' ? x.pathname === to : !!a.closest('.sb-more'));
        });
        root.classList.add('is-going');
        clearTimeout(given); given = setTimeout(back, 30000); // stopped by hand
    });
    const back = () => {
        if (!root.classList.contains('is-going')) return;
        root.classList.remove('is-going');
        document.querySelectorAll('[data-was]').forEach(x => { x.classList.toggle('is-active', !!x.dataset.was); delete x.dataset.was; });
    };
    window.addEventListener('pageshow', e => { if (e.persisted) back(); });

    const net = navigator.connection;
    if (!pagesVersion || net && net.saveData) return;
    const keep = async url => {
        const stop = new AbortController(), late = setTimeout(() => stop.abort(), 20000);
        try {
            const r = await fetch(url, { cache: 'force-cache', credentials: 'same-origin', redirect: 'error', signal: stop.signal });
            return r.ok ? await r.text() : '';
        } catch (e) { return ''; } finally { clearTimeout(late); }
    };
    const ahead = async () => {
        const first = ['clients', 'inbounds', 'nodes', ''], rank = a => { const i = first.indexOf(a.pathname.split('/xui/')[1]); return i < 0 ? 9 : i; };
        const links = [...document.querySelectorAll('.sb-nav a')].sort((a, b) => rank(a) - rank(b)), files = new Set([...document.scripts].map(s => s.src));
        for (const a of links) {
            const text = await keep(a.href);
            for (const m of text.matchAll(/<script src="([^"]+)"/g)) {
                const url = new URL(m[1], location.href).href;
                if (!files.has(url)) { files.add(url); await keep(url); }
            }
        }
    };
    window.addEventListener('load', () => setTimeout(ahead, 2000));
}
