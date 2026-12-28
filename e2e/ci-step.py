# SPDX-License-Identifier: MIT
"""Prints the `run` block of a named workflow step."""
import sys, textwrap

lines = open(sys.argv[1], encoding="utf-8").read().splitlines()
start = next(i for i, l in enumerate(lines) if l.strip() == "- name: " + sys.argv[2])
run = next(i for i in range(start, len(lines)) if lines[i].strip() == "run: |")
indent = len(lines[run]) - len(lines[run].lstrip())
block = []
for l in lines[run + 1:]:
    if l.strip() and len(l) - len(l.lstrip()) <= indent:
        break
    block.append(l)
print(textwrap.dedent("\n".join(block)))
