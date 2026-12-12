"""Download public directory metadata and the three comparison copies. No credentials."""
import json
from pathlib import Path
import sys
import time
from urllib.request import Request, urlopen

from build import ADMIN, BASE

COPIES = {
    'civil': 'https://www.samr.gov.cn/zw/zfxxgk/fdzdgknr/bgt/art/2023/art_60fb3863b7364b759123a42d1df568ca.html',
    'lab2': 'https://fgk.chinatax.gov.cn/zcfgk/c100009/c5193025/content.html',
    'arb': 'https://chinajob.mohrss.gov.cn/h5/c/2022-07-15/356212.shtml',
}
SEARCH = 'https://flk.npc.gov.cn/law-search/search/list'
GROUPS = {
    'nation': [100,101,102,110,120,130,140,150,155,160,170,180,190,195,200,201,210,215,220],
    'jud': [311,320,330,340,350],
}


def save(path, url, query=None):
    if not path.exists():
        req = Request(url)
        if query:
            req.add_header('Content-Type', 'application/json')
            req.data = json.dumps(query).encode()
        with urlopen(req, timeout=30) as response:
            body = response.read()
        if not body or (query and json.loads(body).get('code') != 200):
            raise ValueError(f'Invalid response for {path}')
        path.write_bytes(body)
        time.sleep(1)
    return path.read_bytes()


def collect(folder):
    (folder/'xzpages').mkdir(parents=True, exist_ok=True)
    for key, url in COPIES.items():
        save(folder/key, url)
    save(folder/'lawlist', BASE)
    for i in range(1, 62):
        save(folder/'xzpages'/f'{i}.html', ADMIN+str(i))
    for prefix, codes in GROUPS.items():
        i = 1
        while True:
            query = dict(searchRange=1, sxrq=[], gbrq=[], searchType=2, sxx=[3,4],
                         gbrqYear=[], flfgCodeId=codes, zdjgCodeId=[], searchContent='',
                         pageNum=i, pageSize=50)
            payload = json.loads(save(folder/f'{prefix}{i}.json', SEARCH, query))
            if i*50 >= payload['total']:
                break
            i += 1


if __name__ == '__main__':
    collect(Path(sys.argv[1]))
