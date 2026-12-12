"""Build the 2026-12-12 metadata inventory from saved official pages."""
from collections import Counter
from datetime import date
import hashlib
import json
from pathlib import Path
import re
import sys

from bs4 import BeautifulSoup

BASE = 'https://www.samr.gov.cn/fgs/sjdt/art/2026/art_93a4fbac2ce14ab6baab60b0cd452ef4.html'
ORDERS = 'https://www.ccdi.gov.cn/toutiaon/202611/t20261106_521107.html'
AMEND = 'https://legalinfo.moj.gov.cn/zhfxfzzx/fzzxyw/202611/t20261108_541570.html'
ADMIN = 'https://xzfg.moj.gov.cn/search2.html?PageIndex='
ROOT = Path(__file__).resolve().parent
CHANGED = '突发事件应对法 安全生产法 海岛保护法 职业病防治法 基本医疗卫生与健康促进法 野生动物保护法 森林法 草原法 湿地保护法 防沙治沙法 水土保持法 黑土地保护法 动物防疫法 环境保护税法 航道法'.split()


def check(ok, msg):
    if not ok:
        raise ValueError(msg)


def page(path):
    return BeautifulSoup(path.read_text(encoding='utf8'), 'html.parser')


def laws(source):
    lines = [p.get_text(strip=True) for p in page(source).select('p')]
    check(lines[0] == '中华人民共和国宪法（1982年）', 'unexpected constitution')
    yield dict(kind='constitution', title='中华人民共和国宪法', source=BASE,
               history=lines[:6])
    group = ''
    seen = Counter()
    expected = {}
    for line in lines:
        match = re.fullmatch(r'(.+)（(\d+)件）', line)
        if match:
            group = match[1]
            expected[group] = int(match[2])
            continue
        match = re.fullmatch(r'(\d+)．(.+?)(（\d{4}年.*）)', line)
        if not match:
            continue
        seen[group] += 1
        check(int(match[1]) == seen[group], line)
        title = match[2]
        row = dict(kind='law', title=title, category=group, source=BASE,
                   history_as_of_august=match[3])
        if title.removeprefix('中华人民共和国') in CHANGED:
            row.update(change_source=AMEND, amended_on='2026-11-06')
        if title == '中华人民共和国水法':
            row.update(change_source=ORDERS, next_version_from='2027-03-22')
        yield row
    check(seen == expected and sum(seen.values()) == 302, str(seen))
    for name, effective in [('检察公益诉讼法', '2027-01-01'), ('南极活动与环境保护法', '2027-01-01'),
                            ('反跨境腐败法', '2026-11-06')]:
        yield dict(kind='law', title='中华人民共和国'+name, source=ORDERS,
                   published_on='2026-11-06', valid_from=effective)


def regulations(folder):
    for i in range(1, 62):
        items = page(folder / f'{i}.html').select('li.list-item')
        check(len(items) == (3 if i == 61 else 10), f'page {i}')
        for item in items:
            link = item.select_one('.title a')
            url = link['href']
            check(re.fullmatch(r'https://xzfg.moj.gov.cn/front/law/detail\?LawID=\d+', url), url)
            row = dict(kind='administrative_regulation', title=link.get_text(strip=True),
                       source=url, page=i)
            for key, selector in [('published_on', '.publish-date'), ('valid_from', '.implemented-date')]:
                node = item.select_one(selector)
                if node is None and key == 'valid_from':
                    row['missing_effective_date'] = True
                    continue
                raw = node.get_text(strip=True)
                value = re.search(r'\d{4}-\d{2}-\d{2}', raw)
                check(value, (i, raw, url))
                row[key] = date.fromisoformat(value[0]).isoformat()
            yield row


def build(folder):
    rows = [*laws(folder/'lawlist'), *regulations(folder/'xzpages')]
    check(len({r['title'] for r in rows}) == len(rows) == 909, 'duplicate titles or missing records')
    check(len({r['source'] for r in rows if 'page' in r}) == 603, 'duplicate regulation links')
    check(sum('amended_on' in r for r in rows) == 15, 'amendments')
    other = {r['title']:r for r in rows}
    seen = set()
    output = []
    for prefix, total in [('nation', 967), ('jud', 564)]:
        for i in range(1, (total+49)//50+1):
            payload = json.loads((folder/f'{prefix}{i}.json').read_bytes())
            check(payload['code'] == 200 and payload['total'] == total, 'source inventory changed')
            check(len(payload['rows']) == min(50, total-50*(i-1)), 'incomplete page')
            for x in payload['rows']:
                key = x['bbbs']
                check(key not in seen and re.fullmatch('[a-f0-9]{32}', key), key)
                seen.add(key)
                check(x['sxx'] in (3, 4), key)
                title = x['title']
                row = dict(id=key, title=title, kind=x['flxz'], authority=x['zdjgName'],
                           published_on=x['gbrq'], valid_from=x['sxrq'] or None,
                           listed_status='future' if x['sxx']==4 else 'effective',
                           source='https://flk.npc.gov.cn/detail?id='+key)
                alias = title.removeprefix('第五届')
                if title == '中华人民共和国宪法（2018年修正文本）':
                    alias = '中华人民共和国宪法'
                extra = other.get(alias)
                if extra and 'page' in extra:
                    row['moj'] = extra
                    if extra['published_on'] != x['gbrq']:
                        row['review'] = 'publication_date_or_version'
                    elif extra.get('valid_from') and x['sxrq'] and extra['valid_from'] != x['sxrq']:
                        row['review'] = 'effective_date'
                    elif not x['sxrq'] and extra.get('valid_from'):
                        row['valid_from'] = extra['valid_from']
                        row['date_source'] = 'moj'
                elif extra:
                    row['directory'] = extra
                elif x['flxz'] == '行政法规':
                    row['review'] = 'absent_from_moj'
                if not row['valid_from']:
                    row.setdefault('review', 'no_effective_date')
                output.append(row)
    check(len(seen)==1531, 'missing IDs')
    check(len({r['moj']['source'] for r in output if 'moj' in r})==603, 'MOJ coverage')
    check(len({r['directory']['title'] for r in output if 'directory' in r})==306, 'law coverage')
    return sorted(output, key=lambda r:(r['kind'],r['title'],r['published_on'],r['id']))


if __name__ == '__main__':
    records = build(Path(sys.argv[1]))
    output = ''.join(json.dumps(r, ensure_ascii=False, separators=(',', ':'))+'\n' for r in records)
    digest = hashlib.sha256(output.encode()).hexdigest()
    check(digest == '534c565dd8e667a56dcb28ba8eb129a770b151403ba3c0fe1939ad29f2f5b368',
          'snapshot changed, review differences and use a new date before writing')
    (ROOT/'national-2026-12-12.jsonl').write_bytes(output.encode())
    print(Counter(r['kind'] for r in records), Counter(r.get('review') for r in records))
    print(digest)
