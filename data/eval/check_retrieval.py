"""Read-only evaluation of deployed lawqueryctl via SSH."""
import json
import shlex
import subprocess
import sys
from pathlib import Path


def rows(path):
    return [json.loads(line) for line in Path(path).read_text(encoding="utf8").splitlines()]


def evaluate(alias, release):
    docs = {d["key"]+"@"+d["version"]: d for d in rows("data/corpus/candidates/mainland-expanded.jsonl")}
    cases = rows("data/eval/retrieval-expanded.jsonl")
    commands = ["set -e"]
    prefix = ["kubectl", "-n", "apps", "exec", "deploy/lawquery", "--", "lawqueryctl", "corpus", "query"]
    for case in cases:
        source, article = case["target"].split("#")
        command = prefix + ["--on", case["on"]]
        commands.append(shlex.join(command + ["--name", docs[source]["title"], "--article", article]))
        commands.append(shlex.join(command + ["--query", case["question"], "--vector-only", "--max-distance", "2"]))
    result = subprocess.run(["ssh", "-T", "-o", "BatchMode=yes", "--", alias, "bash", "-se"],
                            input=("\n".join(commands)+"\n").encode(), capture_output=True, timeout=300)
    if result.returncode:
        raise RuntimeError(result.stderr.decode("utf8", "replace")[:500])
    answers = [json.loads(line) for line in result.stdout.splitlines()]
    if len(answers) != 2*len(cases) or any(a["release_id"] != release for a in answers):
        raise ValueError("incomplete or mixed snapshots")
    for case, exact, semantic in zip(cases, answers[::2], answers[1::2]):
        source, article = case["target"].split("#")
        found = exact["citations"] or []
        if len(found) != 1 or found[0]["article"] != article or found[0]["source_url"] != docs[source]["url"]:
            raise ValueError(case["target"])
        ref = found[0]
        body = docs[source]["body"].encode()
        if body[ref["start_byte"]:ref["end_byte"]].decode() != ref["excerpt"]:
            raise ValueError("source offset mismatch")
        hits = semantic["citations"] or []
        rank = next((n for n,h in enumerate(hits,1) if h["id"] == ref["id"]), None)
        print(json.dumps(dict(id=case["id"], release=release, exact=True, rank=rank,
                              distance=hits[rank-1]["vector_distance"] if rank else None,
                              elapsed_ms=semantic["vector_elapsed_ms"])))


if __name__ == "__main__":
    evaluate(sys.argv[1], sys.argv[2])
