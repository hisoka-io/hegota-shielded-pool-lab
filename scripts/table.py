#!/usr/bin/env python3
"""Print the gas table (markdown) from runs/<policy>.jsonl written by scripts/run.sh."""
import json, sys, pathlib

runs = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else "runs")
MODES = {0: "DEFAULT", 1: "VERIFY", 2: "SENDER", 3: "PROOF/ASSERT"}

def rows(policy):
    with open(runs / f"{policy}.jsonl") as f:
        return [json.loads(line) for line in f]

def frames(o):
    return "; ".join(f"{MODES[x['mode']]} {x['gasUsed']:,}+{x['stateGasUsed']:,}s{'' if x['status'] == 1 else ' FAILED'}"
                     for x in o.get("frames") or [])

POLICIES = ("stock", "cap1m", "eip12907", "keyed-stock", "keyed-admit", "keyed-admit-cap1m")

print("| policy | scenario | step | outcome | total gas | frames (execution + state) | intrinsic | admission | refused by | recipient gain | owed |")
print("|---|---|---|---|---:|---|---:|---|---|---:|---:|")
for policy in POLICIES:
    for o in rows(policy):
        if o["step"] == "deploy-pool" and o["scenario"] not in ("A-plain-withdraw", "K-keyed-selfpay"):
            continue
        adm = o.get("admission", "")
        total = f"{o['gasUsed']:,}" if o["included"] else "-"
        intr = f"{o['intrinsicGas']:,}" if o.get("intrinsicGas") else ""
        print(f"| {policy} | {o['scenario']} | {o['step']} | {o['outcome']} | {total} | {frames(o)} | {intr} | {adm} | "
              f"{o.get('revert', '')} | {o.get('recipientGain', '')} | {o.get('owed', '')} |")
