"""Check all three candidate laws against independent official copies and a frozen inventory."""
import hashlib
import json
from pathlib import Path
import re
import sys

from bs4 import BeautifulSoup

from build import ROOT, check

LAWS = {
    'cn-civil-code': ('civil', 1260, 'b2ceb3848c1c008b7644a25bd6b11bab92ec44cb26e616bad5ed92bcaae60b3d'),
    'cn-labor-contract-law': ('lab2', 98, '0a39fe181fb422d62db1507c0ba6ff246252dd2dce592a6d438f056fcd771cba'),
    'cn-labor-dispute-arbitration-law': ('arb', 54, 'd055bd90569de92d8d29174c11bc93b06aa9c3c3a77b0ed9d50179357506c1ac'),
}
HEADER = r'第[一二三四五六七八九十百千零]+条'


def normalize(text):
    return re.sub(r'\s', '', text).translate(str.maketrans(':;,', '：；，'))


def paragraphs(data, count):
    html = BeautifulSoup(data.decode(), 'html.parser')
    lines = [p.get_text().strip() for p in html.select('p')]
    lines = [p for p in lines if p and not re.match(r'^第[一二三四五六七八九十百千零]+(分?编|章|节)|^附\s*则$', p)]
    starts = [i for i, line in enumerate(lines) if re.match(HEADER, line)]
    check(len(starts) == count, 'unexpected number of articles')
    # All three laws end with a single-paragraph commencement article.
    return [''.join(lines[a:b]) for a,b in zip(starts, starts[1:]+[starts[-1]+1])]


def verify(folder):
    catalog = [json.loads(s) for s in (ROOT/'national-2026-12-12.jsonl').read_bytes().splitlines()]
    src = ROOT.parent/'corpus/candidates/mainland-expanded.jsonl'
    docs = [json.loads(s) for s in src.read_bytes().splitlines()]
    for key, (filename, count, digest) in LAWS.items():
        doc, = [d for d in docs if d['key']==key]
        entry, = [r for r in catalog if r['title']==doc['title'] and r['listed_status']=='effective']
        for field in ('authority','published_on','valid_from'):
            check(doc[field]==entry[field], (key,field))
        check(doc['version']==entry['published_on'] and not doc.get('valid_to'), key)
        raw = (folder/filename).read_bytes()
        if hashlib.sha256(raw).hexdigest()!=digest:
            print(filename, 'page bytes changed; inspect provenance before approving')
        articles = re.split(r'\n(?='+HEADER+')', doc['body'])
        check(len(articles)==count, key)
        official = paragraphs(raw, count)
        for n,(left,right) in enumerate(zip(articles,official),1):
            check(normalize(left)==normalize(right), (key,n))
        print(key, count, entry['id'], 'matched')


if __name__ == '__main__':
    verify(Path(sys.argv[1]))
