"""Assemble an offline candidate snapshot. Never writes databases or approval states."""
import argparse
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parent
SOURCES = ROOT.parent / "corpus" / "candidates"


def records(path):
    return [json.loads(line) for line in path.read_bytes().splitlines() if line.strip()]


def key(doc):
    return doc["type"], doc["key"], doc["version"]


def assemble(with_cases=False):
    base = records(SOURCES / "mainland-expanded.jsonl")
    updates = records(SOURCES / "extension-2026-12-15.jsonl")
    inventory = records(ROOT / "national-2026-12-12.jsonl")
    available = {
        (row["title"], row["published_on"], row.get("valid_from"), row.get("authority"))
        for row in inventory if row["listed_status"] == "effective"
    }
    docs = {key(doc): doc for doc in base}
    if len(docs) != len(base) or len({key(doc) for doc in updates}) != len(updates):
        raise ValueError("duplicate source version")
    for doc in updates:
        metadata = (doc["title"], doc["published_on"], doc["valid_from"], doc["authority"])
        if metadata not in available:
            raise ValueError(f"check source metadata for {doc['title']}")
        old = docs.get(key(doc))
        if old and any(old.get(k) != doc.get(k) for k in ("title", "valid_from", "valid_to")):
            raise ValueError(f"unexpected change of validity for {doc['title']}")
        docs[key(doc)] = doc
    if with_cases:
        for doc in records(ROOT.parents[1] / "internal" / "dao" / "corpus" / "case-links.jsonl"):
            if doc["type"] != "case" or key(doc) in docs:
                raise ValueError("unexpected or duplicate case")
            docs[key(doc)] = doc
    return b"".join((json.dumps(doc, ensure_ascii=False, separators=(",", ":")) + "\n").encode()
                    for doc in docs.values())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new JSONL file outside the source inventory")
    parser.add_argument("--with-cases", action="store_true", help="include candidate case summaries for review")
    args = parser.parse_args()
    data = assemble(args.with_cases)
    with args.output.open("xb") as output:
        output.write(data)
