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
