#!/usr/bin/env python3
"""
Parse `govulncheck -format json ./...` streaming JSON output, enrich symbol-reachable
findings with CVSS scores via GitHub Advisories / OSV APIs, write a full Markdown
report for $GITHUB_STEP_SUMMARY, and output a JSON summary identifying Critical
findings (CVSS >= threshold, default 9.0) for deduplicated GitHub Issue creation.
"""

import argparse
import json
import math
import os
import sys
import urllib.error
import urllib.request
from datetime import datetime, timezone


def parse_json_stream(text: str):
    dec = json.JSONDecoder()
    pos = 0
    n = len(text)
    objs = []
    while pos < n:
        while pos < n and text[pos].isspace():
            pos += 1
        if pos >= n:
            break
        obj, pos = dec.raw_decode(text, pos)
        objs.append(obj)
    return objs


def http_get_json(url: str, headers: dict | None = None):
    hdrs = {"User-Agent": "ovalcode-vulncheck", "Accept": "application/json"}
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, headers=hdrs)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            return json.loads(resp.read().decode("utf-8"))
    except (urllib.error.URLError, TimeoutError, json.JSONDecodeError):
        return None


def cvss3_base_score(vector: str) -> float | None:
    """Compute exact CVSS v3.0 / v3.1 base score from a CVSS vector string."""
    if not vector or not (vector.startswith("CVSS:3.0/") or vector.startswith("CVSS:3.1/")):
        return None
    parts = {}
    for seg in vector.split("/")[1:]:
        if ":" in seg:
            k, v = seg.split(":", 1)
            parts[k] = v

    av_map = {"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.20}
    ac_map = {"L": 0.77, "H": 0.44}
    ui_map = {"N": 0.85, "R": 0.62}
    cia_map = {"H": 0.56, "L": 0.22, "N": 0.0}

    scope = parts.get("S")
    if scope not in ("U", "C"):
        return None
    pr_map = (
        {"N": 0.85, "L": 0.68, "H": 0.50}
        if scope == "C"
        else {"N": 0.85, "L": 0.62, "H": 0.27}
    )

    try:
        av = av_map[parts["AV"]]
        ac = ac_map[parts["AC"]]
        pr = pr_map[parts["PR"]]
        ui = ui_map[parts["UI"]]
        c = cia_map[parts["C"]]
        i = cia_map[parts["I"]]
        a = cia_map[parts["A"]]
    except KeyError:
        return None

    iss = 1.0 - ((1.0 - c) * (1.0 - i) * (1.0 - a))
    if iss <= 0:
        return 0.0
    if scope == "U":
        impact = 6.42 * iss
    else:
        impact = 7.52 * (iss - 0.029) - 3.25 * ((iss - 0.02) ** 15)
    if impact <= 0:
        return 0.0

    exploitability = 8.22 * av * ac * pr * ui
    if scope == "U":
        raw = min(impact + exploitability, 10.0)
    else:
        raw = min(1.08 * (impact + exploitability), 10.0)

    # CVSS v3.1 Roundup: smallest 0.1 >= raw (integer rounding to avoid fp drift)
    int_input = round(raw * 100000)
    if (int_input % 10000) == 0:
        return (int_input // 10000) / 10.0
    return (math.floor(int_input / 10000) + 1) / 10.0


def extract_osv_cvss(osv_doc: dict) -> tuple[float | None, str]:
    best_score = None
    best_sev = ""
    if not isinstance(osv_doc, dict):
        return None, ""
    db_spec = osv_doc.get("database_specific") or {}
    if isinstance(db_spec, dict) and db_spec.get("severity"):
        best_sev = str(db_spec["severity"]).upper()

    for sev in osv_doc.get("severity") or []:
        if not isinstance(sev, dict):
            continue
        score_str = str(sev.get("score") or "").strip()
        val = None
        try:
            val = float(score_str)
        except ValueError:
            val = cvss3_base_score(score_str)
        if val is not None and (best_score is None or val > best_score):
            best_score = val
    return best_score, best_sev


def lookup_cvss(osv_id: str, aliases: list[str], gh_token: str) -> tuple[float | None, str, str]:
    """
    Resolve numeric CVSS score + severity label from GitHub Advisories (for GHSA-*)
    with OSV API fallback (for GHSA-* / CVE-* / GO-*).
    Returns (score_or_none, severity_label, source_id).
    """
    gh_headers = {}
    if gh_token:
        gh_headers["Authorization"] = f"Bearer {gh_token}"
        gh_headers["X-GitHub-Api-Version"] = "2022-11-28"

    best_score = None
    best_sev = ""
    best_src = ""

    # 1. Prefer GitHub Global Security Advisories for GHSA aliases (returns numeric CVSS directly).
    ghsas = [a for a in aliases if a.startswith("GHSA-")]
    for ghsa in ghsas[:4]:
        doc = http_get_json(f"https://api.github.com/advisories/{ghsa}", gh_headers)
        if not doc:
            continue
        sev = str(doc.get("severity") or "").upper()
        score = None
        for key in ("cvss_severities",):
            sevs = doc.get(key) or {}
            if isinstance(sevs, dict):
                for ver_key in ("cvss_v4", "cvss_v3"):
                    entry = sevs.get(ver_key) or {}
                    if isinstance(entry, dict) and entry.get("score") is not None:
                        try:
                            v = float(entry["score"])
                            if score is None or v > score:
                                score = v
                        except (TypeError, ValueError):
                            pass
        cvss_obj = doc.get("cvss") or {}
        if score is None and isinstance(cvss_obj, dict) and cvss_obj.get("score") is not None:
            try:
                score = float(cvss_obj["score"])
            except (TypeError, ValueError):
                pass
        if score is not None and (best_score is None or score > best_score):
            best_score = score
            best_sev = sev or best_sev
            best_src = ghsa
        elif sev and not best_sev:
            best_sev = sev
            best_src = ghsa

    # 2. Fallback to OSV API for aliases + advisory ID if score is still missing.
    if best_score is None:
        cves = [a for a in aliases if a.startswith("CVE-")]
        candidates = ghsas[:2] + cves[:2] + [osv_id]
        for cid in candidates:
            doc = http_get_json(f"https://api.osv.dev/v1/vulns/{cid}")
            if not doc:
                continue
            score, sev = extract_osv_cvss(doc)
            if score is not None and (best_score is None or score > best_score):
                best_score = score
                best_sev = sev or best_sev
                best_src = cid
            elif sev and not best_sev:
                best_sev = sev
                best_src = cid

    if not best_sev and best_score is not None:
        if best_score >= 9.0:
            best_sev = "CRITICAL"
        elif best_score >= 7.0:
            best_sev = "HIGH"
        elif best_score >= 4.0:
            best_sev = "MODERATE"
        else:
            best_sev = "LOW"

    return best_score, best_sev or "UNKNOWN", best_src


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--input", required=True, help="Path to govulncheck -format json output")
    ap.add_argument("--summary-out", required=True, help="Path to write Markdown summary")
    ap.add_argument("--report-out", required=True, help="Path to write structured JSON report")
    ap.add_argument("--min-cvss", type=float, default=9.0, help="CVSS threshold for critical issue alerts")
    args = ap.parse_args()

    with open(args.input, "r", encoding="utf-8") as f:
        objs = parse_json_stream(f.read())

    osvs = {}
    findings = []
    for obj in objs:
        if "osv" in obj and isinstance(obj["osv"], dict):
            oid = obj["osv"].get("id")
            if oid:
                osvs[oid] = obj["osv"]
        if "finding" in obj and isinstance(obj["finding"], dict):
            findings.append(obj["finding"])

    # Keep only symbol-reachable findings (trace includes a called function symbol).
    reachable_map = {}
    for fnd in findings:
        oid = fnd.get("osv")
        trace = fnd.get("trace") or []
        if not oid or not trace:
            continue
        # Symbol-level finding has a non-empty function in trace[0].
        first = trace[0] if isinstance(trace[0], dict) else {}
        if not first.get("function"):
            continue
        mod = first.get("module") or "stdlib"
        ver = first.get("version") or ""
        fixed = fnd.get("fixed_version") or ""
        key = (oid, mod)
        if key not in reachable_map:
            reachable_map[key] = {
                "osv": oid,
                "module": mod,
                "version": ver,
                "fixed_version": fixed,
                "symbol": f"{first.get('package', '')}.{first.get('function', '')}".strip("."),
            }

    gh_token = os.environ.get("GITHUB_TOKEN", "")
    all_items = []
    critical_items = []

    for (_, _), item in sorted(reachable_map.items()):
        doc = osvs.get(item["osv"], {})
        aliases = list(doc.get("aliases") or [])
        summary = str(doc.get("summary") or "").strip().replace("\n", " ")
        score, sev, src = lookup_cvss(item["osv"], aliases, gh_token)
        enriched = {
            **item,
            "aliases": aliases,
            "summary": summary,
            "cvss": score,
            "severity": sev,
            "cvss_source": src,
            "url": f"https://pkg.go.dev/vuln/{item['osv']}",
        }
        all_items.append(enriched)
        if score is not None and score >= args.min_cvss:
            critical_items.append(enriched)

    now_utc = datetime.now(timezone.utc).strftime("%Y-%m-%d %H:%M UTC")
    lines = [
        f"## Go Vulnerability Scan (`govulncheck`, `{now_utc}`)",
        "",
        f"- **Reachable vulnerabilities**: {len(all_items)}",
        f"- **Critical (CVSS >= {args.min_cvss:.1f})**: {len(critical_items)}",
        "",
    ]

    if not all_items:
        lines.append("No symbol-reachable Go vulnerabilities found.")
    else:
        lines.extend([
            "| Advisory | Aliases | Module | Version → Fixed | CVSS | Severity | Summary |",
            "|---|---|---|---|---|---|---|",
        ])
        for it in all_items:
            cvss_str = f"**{it['cvss']:.1f}**" if it["cvss"] is not None else "n/a"
            aliases_str = ", ".join(it["aliases"][:3]) or "—"
            ver_str = f"`{it['version']}` → `{it['fixed_version'] or 'none'}`"
            summ = (it["summary"][:110] + "…") if len(it["summary"]) > 110 else it["summary"]
            lines.append(
                f"| [{it['osv']}]({it['url']}) | {aliases_str} | `{it['module']}` | {ver_str} | {cvss_str} | {it['severity']} | {summ} |"
            )

    summary_md = "\n".join(lines) + "\n"
    with open(args.summary_out, "w", encoding="utf-8") as f:
        f.write(summary_md)

    issue_lines = [
        f"Automated daily `govulncheck` scan detected **{len(critical_items)}** symbol-reachable critical vulnerability(ies) with **CVSS >= {args.min_cvss:.1f}** (`{now_utc}`).",
        "",
        "| Advisory | Aliases | Module | Version → Fixed | Called Symbol | CVSS | Summary |",
        "|---|---|---|---|---|---|---|",
    ]
    for it in critical_items:
        aliases_str = ", ".join(it["aliases"][:3]) or "—"
        ver_str = f"`{it['version']}` → `{it['fixed_version'] or 'none'}`"
        issue_lines.append(
            f"| [{it['osv']}]({it['url']}) | {aliases_str} | `{it['module']}` | {ver_str} | `{it['symbol']}` | **{it['cvss']:.1f}** ({it['severity']}) | {it['summary']} |"
        )
    issue_lines.extend([
        "",
        "### Recommended Next Steps",
        "1. Update the affected module(s) (`go get <module>@<fixed_version> && go mod tidy`) or Go toolchain.",
        "2. Verify locally: `make vet && make test && make vulncheck`.",
        "3. Cut a new release tag (`make tag`) and push to publish patched binaries.",
        "",
        "_This issue is automatically updated daily and will auto-close once no reachable vulnerabilities with CVSS >= "
        f"{args.min_cvss:.1f} remain._",
    ])

    report = {
        "scanned_at": now_utc,
        "min_cvss": args.min_cvss,
        "reachable_count": len(all_items),
        "critical_count": len(critical_items),
        "critical": critical_items,
        "all": all_items,
        "issue_body": "\n".join(issue_lines) + "\n",
    }
    with open(args.report_out, "w", encoding="utf-8") as f:
        json.dump(report, f, indent=2)


if __name__ == "__main__":
    main()
