#!/usr/bin/env python3
"""calibrate_backend_potential.py - R908.1b: отчёт для калибровки потенциала.

Соединяет два снимка:
  GET /api/v1/cluster           -> potential каждого бэкенда
  GET /api/v1/admin/throughput  -> живые prefill/decode TPS по (backend, model, context)

Для каждой группы (model, context) печатает таблицу узлов и ранговую
корреляцию Спирмена между Score потенциала и измеренным decode/prefill.
Это НЕ автоматическая калибровка: инструмент показывает, где текущая формула
согласуется с фактами, а где нужны данные/правки коэффициентов.

Пример:
  python scripts/calibrate_backend_potential.py \
    --cluster artifacts/cluster.json \
    --throughput artifacts/throughput.json

Можно передать URL вместо файла (токен берётся из --token, LB_API_TOKEN или
CPPWORKER_API_TOKEN):
  python scripts/calibrate_backend_potential.py \
    --cluster http://127.0.0.1:18081/api/v1/cluster \
    --throughput http://127.0.0.1:18081/api/v1/admin/throughput

Запуск тестов:
  python scripts/test_calibrate_backend_potential.py
"""
from __future__ import annotations

import argparse
import json
import math
import os
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any, Iterable


def load_json(source: str, token: str = "") -> Any:
    """Загрузить JSON из файла или HTTP(S)-URL."""
    if source.startswith("http://") or source.startswith("https://"):
        headers = {}
        if token:
            headers["X-API-Token"] = token
            headers["Authorization"] = "Bearer " + token
        req = urllib.request.Request(source, headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                return json.loads(resp.read().decode("utf-8-sig"))
        except urllib.error.HTTPError as exc:
            raise RuntimeError(f"{source}: HTTP {exc.code}: {exc.reason}") from exc
        except urllib.error.URLError as exc:
            raise RuntimeError(f"{source}: {exc.reason}") from exc
    return json.loads(Path(source).read_text(encoding="utf-8-sig"))


def average_ranks(values: list[float]) -> list[float]:
    """Ранги 1..N со средним рангом для равных значений."""
    order = sorted(range(len(values)), key=lambda i: values[i])
    ranks = [0.0] * len(values)
    i = 0
    while i < len(order):
        j = i + 1
        while j < len(order) and values[order[j]] == values[order[i]]:
            j += 1
        avg = (i + 1 + j) / 2.0
        for k in range(i, j):
            ranks[order[k]] = avg
        i = j
    return ranks


def spearman(x: list[float], y: list[float]) -> float | None:
    """Коэффициент Спирмена. None, если пар <2 или нет вариации."""
    if len(x) != len(y) or len(x) < 2:
        return None
    if len(set(x)) < 2 or len(set(y)) < 2:
        return None
    rx = average_ranks(x)
    ry = average_ranks(y)
    mx = sum(rx) / len(rx)
    my = sum(ry) / len(ry)
    num = sum((a - mx) * (b - my) for a, b in zip(rx, ry))
    den_x = math.sqrt(sum((a - mx) ** 2 for a in rx))
    den_y = math.sqrt(sum((b - my) ** 2 for b in ry))
    den = den_x * den_y
    if den == 0:
        return None
    return num / den


def discordant_pairs(points: list[tuple[float, float]]) -> int | None:
    """Сколько пар идут в разном порядке по Score и TPS."""
    if len(points) < 2:
        return None
    bad = 0
    for i in range(len(points)):
        for j in range(i + 1, len(points)):
            sx = points[i][0] - points[j][0]
            sy = points[i][1] - points[j][1]
            if sx * sy < 0:
                bad += 1
    return bad


def _num(v: Any) -> float:
    try:
        return float(v)
    except (TypeError, ValueError):
        return 0.0


def _fmt(v: float | None, digits: int = 1) -> str:
    if v is None:
        return "-"
    return f"{v:.{digits}f}"


def build_report(cluster: dict[str, Any], throughput: dict[str, Any], min_samples: int = 1) -> dict[str, Any]:
    """Собрать отчёт по двум снимкам (чистая функция для тестов)."""
    backends_by_id = {
        str(b.get("id")): b
        for b in (cluster.get("backends") or [])
        if b and b.get("id") is not None
    }
    groups: dict[tuple[str, int], list[dict[str, Any]]] = {}
    for sample in (throughput.get("samples") or []):
        if not isinstance(sample, dict):
            continue
        decode_samples = int(_num(sample.get("decodeSamples")))
        prefill_samples = int(_num(sample.get("prefillSamples")))
        if decode_samples < min_samples and prefill_samples < min_samples:
            continue
        model = str(sample.get("model") or "(unknown)")
        context = int(_num(sample.get("context")))
        backend_id = str(sample.get("backendId") or "")
        backend = backends_by_id.get(backend_id) or {}
        potential = backend.get("potential") or {}
        components = {}
        for comp in (potential.get("components") or []):
            if not isinstance(comp, dict) or not comp.get("key"):
                continue
            components[str(comp["key"])] = {
                "points": _num(comp.get("points")),
                "value": _num(comp.get("value")),
                "unit": str(comp.get("unit") or ""),
                "known": bool(comp.get("known")),
            }
        inputs = potential.get("inputs") or {}
        groups.setdefault((model, context), []).append({
            "backendId": backend_id,
            "level": potential.get("level") or "",
            "score": _num(potential.get("score")),
            "confidence": _num(potential.get("confidence")),
            "known": bool(potential.get("known")) and bool(potential.get("level")),
            "gpuModel": str(inputs.get("gpuModel") or ""),
            "components": components,
            "decodeTps": _num(sample.get("decodeTps")),
            "prefillTps": _num(sample.get("prefillTps")),
            "decodeSamples": decode_samples,
            "prefillSamples": prefill_samples,
        })

    report_groups = []
    for (model, context), rows in sorted(groups.items(), key=lambda kv: (kv[0][0], kv[0][1])):
        rows.sort(key=lambda r: (not r["known"], -r["score"], r["backendId"]))
        usable = [r for r in rows if r["known"]]
        decode_pairs = [(r["score"], r["decodeTps"]) for r in usable if r["decodeTps"] > 0]
        prefill_pairs = [(r["score"], r["prefillTps"]) for r in usable if r["prefillTps"] > 0]
        report_groups.append({
            "model": model,
            "context": context,
            "rows": rows,
            "usableBackends": len(usable),
            "spearmanDecode": spearman([p[0] for p in decode_pairs], [p[1] for p in decode_pairs]),
            "spearmanPrefill": spearman([p[0] for p in prefill_pairs], [p[1] for p in prefill_pairs]),
            "decodeDiscordant": discordant_pairs(decode_pairs),
            "prefillDiscordant": discordant_pairs(prefill_pairs),
            "componentCorrelations": {
                "decode": component_correlations(rows, "decodeTps"),
                "prefill": component_correlations(rows, "prefillTps"),
            },
        })
    return {
        "backends": len(backends_by_id),
        "samples": len(throughput.get("samples") or []),
        "groups": report_groups,
    }


def component_correlations(rows: list[dict[str, Any]], tps_key: str) -> dict[str, dict[str, Any]]:
    """Ранговая корреляция points каждого компонента потенциала с TPS."""
    keys = sorted({key for row in rows for key in (row.get("components") or {})})
    out: dict[str, dict[str, Any]] = {}
    for key in keys:
        pairs: list[tuple[float, float]] = []
        for row in rows:
            comp = (row.get("components") or {}).get(key) or {}
            tps = _num(row.get(tps_key))
            if comp.get("known") and tps > 0:
                pairs.append((_num(comp.get("points")), tps))
        points = [p[0] for p in pairs]
        out[key] = {
            "spearman": spearman(points, [p[1] for p in pairs]),
            "n": len(pairs),
            "varying": len(set(points)) > 1,
            "minPoints": min(points) if points else None,
            "maxPoints": max(points) if points else None,
        }
    return out


def render_report(report: dict[str, Any]) -> str:
    lines = []
    lines.append("Backend potential calibration report")
    lines.append(f"backends: {report.get('backends', 0)}, throughput samples: {report.get('samples', 0)}")
    groups = report.get("groups") or []
    if not groups:
        lines.append("")
        lines.append("No throughput samples. Enable LB_POTENTIAL_PLACEMENT=shadow, generate requests and retry.")
        return "\n".join(lines)
    for group in groups:
        lines.append("")
        lines.append(f"Model: {group['model']}    context: {group['context']}")
        lines.append("backend                         level  score  conf   decode_tps prefill_tps  dec_n  pre_n")
        for r in group["rows"]:
            lines.append(
                f"{r['backendId'][:30]:30}  {str(r['level'] or '-'):5}  "
                f"{_fmt(r['score'] if r['known'] else None, 1):>5}  "
                f"{_fmt(r['confidence'] if r['known'] else None, 2):>5}  "
                f"{_fmt(r['decodeTps'], 1):>10} {_fmt(r['prefillTps'], 1):>10}  "
                f"{r['decodeSamples']:>5}  {r['prefillSamples']:>5}"
            )
        lines.append(
            f"Spearman(score, decode)={_fmt(group['spearmanDecode'], 3)}  "
            f"Spearman(score, prefill)={_fmt(group['spearmanPrefill'], 3)}  "
            f"usable_backends={group['usableBackends']}"
        )
        comps = group.get("componentCorrelations") or {}
        dec = comps.get("decode") or {}
        pre = comps.get("prefill") or {}
        if dec or pre:
            lines.append("Component correlations (component points vs TPS):")
            for key in sorted(set(dec.keys()) | set(pre.keys())):
                d = dec.get(key) or {}
                pr = pre.get(key) or {}
                note = ""
                if d and not d.get("varying", True):
                    note = "  [no variation: points frozen]"
                lines.append(
                    f"  {key:14} decode={_fmt(d.get('spearman'), 3):>6} (n={d.get('n', 0)})  "
                    f"prefill={_fmt(pr.get('spearman'), 3):>6} (n={pr.get('n', 0)})  "
                    f"points={_fmt(d.get('minPoints'), 1)}..{_fmt(d.get('maxPoints'), 1)}{note}"
                )
        if group["usableBackends"] < 2:
            lines.append("Verdict: need at least two backends with known potential in this group.")
        elif group["spearmanDecode"] is None:
            lines.append("Verdict: not enough positive decode samples (or no score variation).")
        elif group["spearmanDecode"] >= 0.8:
            lines.append("Verdict: Score order agrees with decode; keep collecting samples.")
        elif group["spearmanDecode"] >= 0.3:
            lines.append("Verdict: weak agreement; review weights/thresholds before soft placement.")
        else:
            lines.append("Verdict: mismatch; formula needs calibration before placement changes.")
    return "\n".join(lines)


def main(argv: Iterable[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--cluster", required=True, help="cluster JSON file or /api/v1/cluster URL")
    parser.add_argument("--throughput", required=True, help="throughput JSON file or /api/v1/admin/throughput URL")
    parser.add_argument("--token", default="", help="API token for URLs (fallback: LB_API_TOKEN / CPPWORKER_API_TOKEN)")
    parser.add_argument("--min-samples", type=int, default=1, help="minimum observations in a sample (default: 1)")
    parser.add_argument("--json-out", default="", help="optional path to write the machine-readable report")
    args = parser.parse_args(argv)
    token = args.token or os.environ.get("LB_API_TOKEN") or os.environ.get("CPPWORKER_API_TOKEN") or ""
    try:
        cluster = load_json(args.cluster, token)
        throughput = load_json(args.throughput, token)
    except Exception as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    report = build_report(cluster, throughput, max(1, args.min_samples))
    print(render_report(report))
    if args.json_out:
        Path(args.json_out).write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(f"\nJSON report: {args.json_out}")
    return 0


if __name__ == "__main__":
    try:
        sys.stdout.reconfigure(encoding="utf-8")
    except Exception:
        pass
    raise SystemExit(main())
