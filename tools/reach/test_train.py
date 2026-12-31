from train import generate, validate, atomic
from pathlib import Path
import tempfile

train = list(generate(11, 1200, 6000))
val = list(generate(12, 500, 8000))
validate(train, val)
for a, b in [
    (train[:20], val),
    (val, train),
    (train, train),
    (train, [dict(v, verified=False) for v in val]),
    (train, [dict(v, family=train[0]["family"]) for v in val]),
]:
    try:
        validate(a, b)
    except ValueError:
        continue
    raise AssertionError("unsafe label split")
with tempfile.TemporaryDirectory() as d:
    p = Path(d) / "state.json"
    atomic(p, dict(version=1))
    try:
        atomic(p, dict(loss=float("nan")))
    except ValueError:
        pass
    assert p.read_text() == '{"version":1}'
print(
    "PASS chronology, family, duplicate, guesses, low labels and failed atomic update"
)

a, b, c = [set(r["family"] for r in generate(seed, 500, 0)) for seed in (11, 12, 91)]
assert not (a & b or b & c or c & a)
assert all(r["x"][1] < 5 for r in generate(8, 5760, 1, True, modes=(0,)))
print("PASS mechanism holdout and normal history rejection gate")
