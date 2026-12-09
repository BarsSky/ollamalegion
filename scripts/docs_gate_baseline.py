#!/usr/bin/env python3
# docs_gate_baseline.py - R865: known-debt baseline for the documentation gates.
#
# WHY. Two gates (verify-doc-pairs.py, verify-docs-complete.py) check the whole
# docs/ tree. The repository already contains RU-only historical documents
# (tracked in git long before this release), so the gates are red on main. A red
# gate is ignored in practice, and that hides NEW regressions.
#
# WHAT. The baseline file scripts/docs-gate-baseline.json records the known
# problems per gate. A gate fails only on problems that are NOT in the baseline;
# known ones are reported as debt. The baseline can only shrink: resolved entries
# are reported as stale and should be removed (the file is rewritten with
# --update-baseline).
#
# Usage (from a gate script):
#   from docs_gate_baseline import apply_baseline
#   new = apply_baseline('verify-doc-pairs', problems)   # [] = gate passes
# and to record the current state deliberately:
#   python scripts/verify-doc-pairs.py --update-baseline

import io
import json
import os
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), '..'))
BASELINE = os.path.join(ROOT, 'scripts', 'docs-gate-baseline.json')
NOTE = ('R865: known documentation debt (historical RU-only documents and '
        'generated index rows). Only shrink: new problems must be fixed, not added. '
        'Rewrite with --update-baseline after removing fixed entries.')


def _load():
    if not os.path.exists(BASELINE):
        return {'note': NOTE, 'known': {}}
    try:
        data = json.load(io.open(BASELINE, encoding='utf-8'))
    except Exception:
        return {'note': NOTE, 'known': {}}
    data.setdefault('known', {})
    return data


def apply_baseline(gate, problems):
    """Return NEW problems (not in the baseline); [] means the gate passes."""
    data = _load()
    known = list(data['known'].get(gate, []))

    if '--update-baseline' in sys.argv:
        data['note'] = NOTE
        data['known'][gate] = sorted(set(problems))
        io.open(BASELINE, 'w', encoding='utf-8', newline='\n').write(
            json.dumps(data, ensure_ascii=False, indent=2, sort_keys=True) + '\n')
        print('baseline updated: %d known problems for %s' % (len(problems), gate))
        return []

    known_set = set(known)
    new = [p for p in problems if p not in known_set]
    stale = [k for k in known if k not in set(problems)]
    if problems and not new:
        print('known debt: %d problem(s) filtered by baseline (%s)' % (len(problems), gate))
    if stale:
        print('NOTE: baseline has %d resolved entr(ies) for %s - remove them '
              'with --update-baseline' % (len(stale), gate))
    if new:
        print('NEW PROBLEMS (%d):' % len(new))
        for p in new:
            print('  -', p)
    return new