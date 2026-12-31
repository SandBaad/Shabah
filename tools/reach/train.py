"""One-thread offline jobs. Numeric tree data only, no executable serialization."""

import os
import time
import json
import math
import resource
import argparse
from pathlib import Path

for k in (
    "OMP_NUM_THREADS",
    "OPENBLAS_NUM_THREADS",
    "MKL_NUM_THREADS",
    "NUMEXPR_NUM_THREADS",
    "BLIS_NUM_THREADS",
):
    os.environ[k] = "1"


def clock():
    return (time.monotonic(), time.process_time())


def record(name, start, **extra):
    wall, cpu = time.monotonic() - start[0], time.process_time() - start[1]
    rss = int(
        next(
            x.split()[1]
            for x in Path("/proc/self/status").read_text().splitlines()
            if x.startswith("VmRSS:")
        )
    )
    print(
        json.dumps(
            dict(
                stage=name,
                seconds=wall,
                cpu=cpu,
                core_pct=100 * cpu / wall,
                rss_kib=rss,
                peak_kib=resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,
                **extra,
            )
        ),
        flush=True,
    )


start = clock()
import numpy as np
import lightgbm as lgb
import sklearn
import river
from river.anomaly import HalfSpaceTrees
from sklearn.ensemble import IsolationForest

caps = [10000, 5000, 10000, 1, 1, 2000, 1, 30000, 60000, 60000, 1, 5000]


def transform(x):
    if len(x) != len(caps) or any(not math.isfinite(a) or a < 0 for a in x):
        raise ValueError("invalid row")
    return [
        math.log1p(min(a, b)) / math.log1p(b) if b > 1 else min(a, b)
        for a, b in zip(x, caps)
    ]


def generate(seed, count, first, normal=False, modes=None):
    # Explicit, disjoint mechanism sets for the offline experiment.
    if modes is None:
        modes = {11: (0, 1, 2), 12: (3,), 77: (4,), 91: (4,)}.get(seed, (0, 1, 2, 3, 4))
    rng = np.random.default_rng(seed)
    for i in range(count):
        fault = not normal and rng.random() < 0.45
        mode = modes[int(rng.integers(len(modes)))]
        n = int(rng.integers(20, 120))
        if mode == 3:
            n = 16 if i % 2 else 160
        if mode == 1:
            n *= 3
        early = int(rng.binomial(n, 0.73 if fault and mode != 2 else 0.12))
        if mode == 4 and not fault and rng.random() < 0.2:
            early = int(0.55 * n)
        r = int(rng.integers(3, 5))
        complete = n - early
        reply = int(rng.binomial(complete, 0.41 if fault else 0.93))
        gap = int(rng.integers(80, 2000))
        v = [
            n,
            r,
            int(rng.binomial(reply, 0.60)),
            early / n,
            reply / max(1, complete),
            int(rng.integers(10, 300)) + (180 if fault else 0),
            float(rng.beta(2, 7)),
            int(rng.integers(100, 3000)),
            gap,
            gap * 0.3,
            float(rng.beta(4 if fault else 1, 8)),
            abs(r - 7),
        ]
        yield dict(
            minute=first + i,
            family=f"mode-{mode}",
            episode=f"{seed}-{i}",
            label=int(fault),
            verified=True,
            x=v,
        )


def flatten(root, unpack):
    tree = []

    def visit(n):
        k = len(tree)
        tree.append(None)
        f, t, v, l, r = unpack(n)
        tree[k] = dict(
            F=int(f),
            T=float(t),
            V=float(v),
            L=visit(l) if l is not None else -1,
            R=visit(r) if r is not None else -1,
        )
        return k

    visit(root)
    return tree


def mass(n):
    if hasattr(n, "feature"):
        return n.feature, n.threshold, n.r_mass, n.left, n.right
    return -1, 0, n.r_mass, None, None


def adjustment(n):
    if n <= 1:
        return 0
    if n == 2:
        return 1
    return 2 * (math.log(n - 1) + np.euler_gamma) - 2 * (n - 1) / n


def isolate(t):
    def lookup(k):
        a, b = t.children_left[k], t.children_right[k]
        if a < 0:
            return -1, 0, adjustment(t.n_node_samples[k]), None, None
        return t.feature[k], t.threshold[k], 0, a, b

    return flatten(0, lookup)


def gradient(n):
    if "leaf_value" in n:
        return -1, 0, n["leaf_value"], None, None
    if n["decision_type"] != "<=" or n["missing_type"] not in ("None", "NaN"):
        raise ValueError("split")
    return n["split_feature"], n["threshold"], 0, n["left_child"], n["right_child"]


def matrix(rows):
    return np.array([transform(r["x"]) for r in rows])


def counts(rows):
    return [sum(r["label"] == y for r in rows) for y in (0, 1)]


def validate(train, val):
    seen = set()
    for block, floor in ((train, 100), (val, 50)):
        if min(counts(block)) < floor:
            raise ValueError("INSUFFICIENT_LABELS")
        for r in block:
            if (
                r["episode"] in seen
                or r["verified"] is not True
                or r["label"] not in (0, 1)
            ):
                raise ValueError("episode not verified or duplicated")
            seen.add(r["episode"])
    if {r["family"] for r in train} & {r["family"] for r in val}:
        raise ValueError("family overlap")
    if max(r["minute"] for r in train) >= min(r["minute"] for r in val):
        raise ValueError("chronology")


def wilson(k, n):
    if not n:
        return [0, 1]
    p = k / n
    z = 1.96
    d = 1 + z * z / n
    return [
        (
            p
            + z * z / (2 * n)
            + sign * z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n))
        )
        / d
        for sign in (-1, 1)
    ]


def atomic(path, x):
    tmp = path.with_suffix(".new")
    tmp.write_text(json.dumps(x, allow_nan=False, separators=(",", ":")))
    tmp.replace(path)


def jobs(history, train, val, lab, job="both"):
    t = clock()
    if not history:
        raise ValueError("INSUFFICIENT_HISTORY")
    if not val:
        raise ValueError("INSUFFICIENT_VALIDATION")
    last = history[-1]["minute"]
    rows = [
        r
        for r in history
        if last - 20160 < r["minute"] <= last and r.get("healthy") is True
    ]
    if (
        len(rows) < 2880
        or len({r["minute"] // 1440 for r in rows}) < 3
        or len({r["x"][0] for r in rows}) < 3
    ):
        raise ValueError("INSUFFICIENT_HISTORY")
    if last >= min(r["minute"] for r in val):
        raise ValueError("validation precedes history")
    m = matrix(rows)
    h = HalfSpaceTrees(n_trees=10, height=8, window_size=250, seed=42)
    for x in m[-500:]:
        h.learn_one(dict(enumerate(x)))
    forest = IsolationForest(
        n_estimators=64, max_samples=256, random_state=42, n_jobs=1
    ).fit(m)
    if not all(list(f) == list(range(len(caps))) for f in forest.estimators_features_):
        raise ValueError("feature order")
    record(
        "hst_if_fit", t, rows=len(rows), gaps=last - rows[0]["minute"] + 1 - len(rows)
    )
    booster = None
    if job != "if":
        validate(train, val)
        t = clock()
        booster = lgb.train(
            dict(
                objective="binary",
                verbosity=-1,
                learning_rate=0.07,
                num_leaves=15,
                min_data_in_leaf=20,
                num_threads=1,
                seed=42,
                force_col_wise=True,
                deterministic=True,
            ),
            lgb.Dataset(matrix(train), label=[r["label"] for r in train]),
            num_boost_round=64,
        )
        if booster.num_trees() != 64:
            raise ValueError("unsupported tree count")
        record("lgb_fit", t, train=counts(train), validation=counts(val))
        pred = booster.predict(matrix(val), num_threads=1) >= 0.5
        for sl in [slice(None, len(val) // 2), slice(len(val) // 2, None)]:
            y = np.array([r["label"] for r in val])[sl]
            p = pred[sl]
            tp, fp = int(sum(p[y == 1])), int(sum(p[y == 0]))
            pos, neg = int(sum(y)), int(sum(1 - y))
            print(
                json.dumps(
                    dict(
                        stage="gate",
                        tp=tp,
                        fp=fp,
                        pos=pos,
                        neg=neg,
                        tpr95=wilson(tp, pos),
                        fpr95=wilson(fp, neg),
                    )
                )
            )
            if not min(pos, neg) or tp / pos < 0.80 or fp / neg > 0.10:
                raise ValueError("unstable validation")
    healthy = matrix([r for r in val if r["verified"] is True and r["label"] == 0])
    if len(healthy) < 50:
        raise ValueError("INSUFFICIENT_VALIDATION")
    hi = float(np.quantile(-forest.score_samples(healthy), 0.99))
    hh = float(np.quantile([h.score_one(dict(enumerate(v))) for v in healthy], 0.99))
    model = dict(
        Version=1,
        Lab=lab,
        Schema="lab12-v1" if lab else "counts-v1",
        Caps=caps,
        Seed=42,
        Window=250,
        Depth=8,
        Warm=True,
        First=rows[-500]["minute"],
        Last=last,
        Fitted=max(r["minute"] for r in val),
        H=[flatten(x, mass) for x in h.trees],
        I=[isolate(x.tree_) for x in forest.estimators_],
        B=[]
        if booster is None
        else [
            flatten(x["tree_structure"], gradient)
            for x in booster.dump_model()["tree_info"]
        ],
        Norm=adjustment(256),
        CutIF=hi,
        CutH=hh,
    )
    return model, h, forest, booster


def run():
    global caps
    a = argparse.ArgumentParser()
    a.add_argument("dir", type=Path)
    a.add_argument("--field", type=Path)
    a.add_argument("--if-only", action="store_true")
    a.add_argument("--bench", action="store_true")
    args = a.parse_args()
    record("import", start, versions=[m.__version__ for m in (np, river, sklearn, lgb)])
    out = args.dir / ("field" if args.field else "lab")
    out.mkdir(exist_ok=True, parents=True)
    if args.field:
        caps = [10000, 5000]
        if args.field.stat().st_size > 16 << 20:
            raise ValueError("dataset size")
        data = json.loads(args.field.read_text())
        history, train, val = [
            sorted(data[k], key=lambda r: r["minute"])
            for k in ("history", "train", "validation")
        ]
        train, val = (
            [r for r in block if r.get("verified") is True and r.get("label") in (0, 1)]
            for block in (train, val)
        )
        if len(set(r["minute"] for r in history)) != len(history):
            raise ValueError("duplicate")
        if args.if_only and not val:
            # Hold out the last reviewed day for the historical comparison only.
            if not history:
                raise ValueError("INSUFFICIENT_HISTORY")
            split = history[-1]["minute"] - 1440
            val = [
                dict(r, verified=True, label=0)
                for r in history
                if r["minute"] > split and r.get("healthy") is True
            ]
            history = [r for r in history if r["minute"] <= split]
        if not val:
            raise ValueError("INSUFFICIENT_VALIDATION")
        prior = out / "model.json"
        if (
            prior.exists()
            and max(r["minute"] for r in val) - json.loads(prior.read_text())["Fitted"]
            < 1440
        ):
            raise ValueError("daily limit")
    else:
        history = [
            dict(r, healthy=True) for r in generate(8, 5760, 1, True, modes=(0,))
        ]
        train = list(generate(11, 1200, 6000))
        val = list(generate(12, 500, 8000))
    model, h, i, b = jobs(
        history, train, val, not args.field, "if" if args.if_only else "both"
    )
    atomic(out / "model.json", model)
    if args.field or args.if_only:
        return

    def score(x):
        row = dict(enumerate(x))
        a = np.array([x])
        y = [
            h.score_one(row),
            -float(i.score_samples(a)[0]),
            float(b.predict(a, num_threads=1, raw_score=True)[0]),
        ]
        h.learn_one(row)
        return y

    tests = list(generate(77, 610, 9000))
    assert not {r["family"] for r in tests} & {r["family"] for r in train + val}
    with (out / "golden.jsonl").open("w") as f:
        for j, r in enumerate(tests):
            x = transform(r["x"])
            if j < 3:
                node = [model["H"], model["I"], model["B"]][j][0][0]
                x[node["F"]] = node["T"]
            print(json.dumps(dict(X=x, Y=score(x))), file=f)
    if args.bench:
        for n, period in [(2, 60), (20, 1), (500, 0)]:
            dt = []
            t = clock()
            for j in range(n):
                tic = time.monotonic_ns()
                score(transform(tests[j]["x"]))
                dt.append((time.monotonic_ns() - tic) / 1e3)
                if period:
                    time.sleep(max(0, t[0] + (j + 1) * period - time.monotonic()))
            record(
                "reference",
                t,
                rows=n,
                interval=period,
                p95_us=float(np.quantile(dt, 0.95)),
                cpu_us_row=(time.process_time() - t[1]) * 1e6 / n,
            )


if __name__ == "__main__":
    run()
