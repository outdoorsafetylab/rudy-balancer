#!/usr/bin/env python3
"""Generate the static data file for one Rudy Map report period.

    tools/report/generate.py 2026-Q2

Writes webroot/reports/<period>.json and rebuilds index.json, the list the
/reports page reads. Needs `bq` and `gcloud`
logged in with read access to the rudymap project. Only aggregates
leave this script: no User-Agent, Referer or per-day cross tables.

Apps are recognized by the User-Agent prefixes registered in rudy-balancer's
public config/downstreams.yaml, read at the commit master points to,
or at DOWNSTREAMS_REV to reproduce an earlier report; the report records
which commit it used.
"""
import datetime
import json
import os
import re
import subprocess
import sys
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
OUT_DIR = os.path.join(REPO, "webroot", "reports")
PROJECT = "rudymap"
TAIPEI = datetime.timezone(datetime.timedelta(hours=8))
PERIOD_RE = re.compile(r"^(\d{4})-(Q[1-4]|H[12]|Y)$")
DOWNSTREAMS_REPO = "https://github.com/outdoorsafetylab/rudy-balancer"
DOWNSTREAMS_RAW = "https://raw.githubusercontent.com/outdoorsafetylab/rudy-balancer/{rev}/config/downstreams.yaml"
# Categories redirects.sql assigns itself. A registered id equal to one of
# these would merge two different things into one row.
SQL_APPS = {"garmin", "browser", "ios_other", "other"}
SQL_APP_PREFIX = "undisclosed_"
# User-Agent prefixes redirects.sql matches before the registry. A registered
# prefix overlapping one of these would never be counted as its app.
SQL_UA_PREFIXES = ("TaiwanTopo/", "qtvtm/", "okhttp/")
# Ids redirects.sql emits itself (file names, okhttp/, qtvtm/) or scales by a
# factor for records before 2026-09-25. Renamed in the registry, they would
# split one app into two rows or change earlier periods' numbers.
SQL_USED_IDS = {"gts", "carto", "locus", "wadi"}


def period_range(period):
    """Return [start, end) as dates in Asia/Taipei calendar days."""
    m = PERIOD_RE.match(period)
    if not m:
        raise ValueError(f"period must look like 2026-Q2, 2026-H1 or 2026-Y: {period}")
    year, part = int(m.group(1)), m.group(2)
    if part == "Y":
        first, months = 1, 12
    elif part[0] == "H":
        first, months = (int(part[1]) - 1) * 6 + 1, 6
    else:
        first, months = (int(part[1]) - 1) * 3 + 1, 3
    start = datetime.date(year, first, 1)
    end_month = first + months
    end = datetime.date(year + (end_month - 1) // 12, (end_month - 1) % 12 + 1, 1)
    return start, end


def previous_period(period):
    m = PERIOD_RE.match(period)
    year, part = int(m.group(1)), m.group(2)
    if part == "Y":
        return f"{year - 1}-Y"
    kind, n = part[0], int(part[1])
    if n > 1:
        return f"{year}-{kind}{n - 1}"
    return f"{year - 1}-{kind}{4 if kind == 'Q' else 2}"


def parse_downstreams(text):
    """Read the parts of downstreams.yaml the report needs: each entry's id,
    name and user_agents.

    The standard library has no YAML parser, and the file's layout is fixed
    by rudy-balancer's `go test ./downstream/`: a `downstreams:` list of
    entries whose values are plain or quoted scalars, or lists of them.
    Anything else stops the report instead of being guessed at.
    """
    entries, entry, key, item_indent, key_indent = [], None, None, None, None
    for n, line in enumerate(text.splitlines(), 1):
        stripped = line.strip()
        if not stripped or stripped.startswith("#") or line == "downstreams:":
            continue
        indent = len(line) - len(line.lstrip(" "))
        m = re.match(r"^- ([a-z_]+):(?: (.*))?$", stripped)
        if m and (item_indent is None or indent == item_indent):
            item_indent = indent
            key_indent = indent + 2
            entry = {}
            entries.append(entry)
            key, value = m.group(1), m.group(2)
        elif entry is not None and indent > item_indent and stripped.startswith("- "):
            if key is None or not isinstance(entry.get(key), list):
                raise ValueError(f"downstreams.yaml:{n}: list item outside a list")
            item = stripped[2:]
            if re.match(r"^[A-Za-z_]+:(?: |$)", item):
                raise ValueError(f"downstreams.yaml:{n}: mapping in a list: {item!r}")
            entry[key].append(_scalar(item, n))
            continue
        elif entry is not None and indent == key_indent:
            m = re.match(r"^([a-z_]+):(?: (.*))?$", stripped)
            if not m:
                raise ValueError(f"downstreams.yaml:{n}: cannot read {stripped!r}")
            key, value = m.group(1), m.group(2)
        else:
            raise ValueError(f"downstreams.yaml:{n}: cannot read {stripped!r}")
        if value is None or value.strip() == "" or value.lstrip().startswith("#"):
            entry[key] = []
        else:
            entry[key] = _scalar(value, n)
    return entries


def _scalar(value, n):
    value = value.strip()
    if value.startswith('"'):
        return json.loads(value)
    if value.startswith("'"):
        if not value.endswith("'") or len(value) < 2:
            raise ValueError(f"downstreams.yaml:{n}: unterminated {value!r}")
        return value[1:-1].replace("''", "'")
    if value[0] in "[{&*!|>%@`":
        raise ValueError(f"downstreams.yaml:{n}: unsupported YAML {value!r}")
    # A plain scalar ends at " #", where a comment starts.
    return value.split(" #", 1)[0].rstrip()


def load_downstreams():
    """Return (rev, entries) for rudy-balancer's registry at a fixed commit."""
    rev = os.environ.get("DOWNSTREAMS_REV")
    if not rev:
        out = subprocess.run(["git", "ls-remote", DOWNSTREAMS_REPO, "refs/heads/master"],
                             check=True, capture_output=True, text=True).stdout
        rev = out.split()[0]
    if not re.fullmatch(r"[0-9a-f]{40}", rev):
        raise ValueError(f"DOWNSTREAMS_REV must be a full commit SHA: {rev}")
    with urllib.request.urlopen(DOWNSTREAMS_RAW.format(rev=rev)) as resp:
        entries = parse_downstreams(resp.read().decode("utf-8"))
    return rev, check_downstreams(entries)


def check_downstreams(entries):
    for e in entries:
        if not isinstance(e.get("id"), str) or not isinstance(e.get("name"), str):
            raise ValueError(f"downstreams.yaml entry without id or name: {e}")
        if e["id"] in SQL_APPS or e["id"].startswith(SQL_APP_PREFIX):
            raise ValueError(f"downstreams.yaml id {e['id']!r} is a category redirects.sql assigns itself")
        uas = e.get("user_agents") or []
        if not isinstance(uas, list) or not all(isinstance(ua, str) and ua for ua in uas):
            raise ValueError(f"downstreams.yaml {e['id']}: user_agents must be a list of strings")
        for ua in uas:
            for p in SQL_UA_PREFIXES:
                if ua.startswith(p) or p.startswith(ua):
                    raise ValueError(f"downstreams.yaml {e['id']}: {ua!r} overlaps {p!r}, "
                                     "which redirects.sql matches first")
    ids = [e["id"] for e in entries]
    if len(ids) != len(set(ids)):
        raise ValueError("downstreams.yaml repeats an id")
    missing = SQL_USED_IDS - set(ids)
    if missing:
        raise ValueError(f"downstreams.yaml lacks ids redirects.sql relies on: {sorted(missing)}")
    return entries


DOWNSTREAMS_REV, DOWNSTREAMS = None, []


def bq(sql, start, end):
    with open(os.path.join(HERE, "redirects.sql")) as f:
        redirects = f.read()
    query = f"WITH r AS (\n{redirects}\n)\n{sql}"
    prefixes, ids = [], []
    for e in DOWNSTREAMS:
        for ua in e.get("user_agents") or []:
            prefixes.append(ua)
            ids.append(e["id"])
    out = subprocess.run(
        ["bq", "query", "--quiet", "--use_legacy_sql=false", "--format=json", "--max_rows=10000",
         f"--project_id={PROJECT}",
         f"--parameter=start:DATE:{start.isoformat()}",
         f"--parameter=end:DATE:{end.isoformat()}",
         f"--parameter=ua_prefixes:ARRAY<STRING>:{json.dumps(prefixes)}",
         f"--parameter=ua_ids:ARRAY<STRING>:{json.dumps(ids)}",
         query],
        check=True, capture_output=True, text=True,
    ).stdout
    return json.loads(out or "[]")


def num(v):
    return round(float(v or 0))


def totals(start, end):
    """Hikers go out on weekends and long holidays, so the headline is a weekly
    rate plus the Friday-to-Sunday share, not a raw period total."""
    # Download counts are SUM(weight): one per client fetching a file, or, for
    # records without a client ID, redirects scaled by a factor (redirects.sql).
    row = bq("""
SELECT
  SUM(IF(NOT bot, weight, 0)) AS downloads,
  COUNTIF(NOT bot) AS redirects,
  SUM(IF(NOT bot, size * weight, 0)) AS bytes,
  COUNTIF(bot) AS bots,
  COUNTIF(NOT bot AND client IS NULL) AS no_client,
  COUNTIF(gts_check) AS gts_checks,
  SUM(IF(NOT bot AND STARTS_WITH(app, 'undisclosed_'), weight, 0)) AS undisclosed,
  SUM(IF(NOT bot AND country = 'TW', weight, 0)) AS taiwan,
  -- BigQuery DAYOFWEEK: 1 = Sunday, 6 = Friday, 7 = Saturday.
  SUM(IF(NOT bot AND EXTRACT(DAYOFWEEK FROM day) IN (6, 7, 1), weight, 0)) AS fri_to_sun,
  -- Android's default UA fetching exactly what rudymap.tw/app offers OruxMaps.
  -- Only an inference (any app can send Dalvik/); the report states it as
  -- such and keeps these under unknown.
  SUM(IF(NOT bot AND app = 'undisclosed_dalvik', weight, 0)) AS dalvik,
  SUM(IF(NOT bot AND app = 'undisclosed_dalvik' AND file IN (
    'MOI_OSM_Taiwan_TOPO_Rudy.map.zip', 'MOI_OSM_Taiwan_TOPO_Rudy_hs_style.zip',
    'MOI_OSM_Taiwan_TOPO_Lite.map.zip', 'MOI_OSM_Taiwan_TOPO_Lite_style.zip',
    'hgtmix.zip', 'hgt90.zip'), weight, 0)) AS dalvik_oruxmaps_files
FROM r""", start, end)[0]
    t = {k: num(v) for k, v in row.items()}
    # The period's length travels with its totals, so a page can turn any of
    # them into an exact weekly rate; per_week is rounded, and scaling another
    # total by it rounds twice.
    t["days"] = (end - start).days
    t["per_week"] = round(t["downloads"] * 7 / t["days"])
    return t


def breakdown(dim, start, end):
    rows = bq(f"""
SELECT {dim} AS key, SUM(weight) AS downloads, SUM(size * weight) AS bytes
FROM r WHERE NOT bot GROUP BY 1 ORDER BY 2 DESC""", start, end)
    return [{"key": r["key"], "downloads": num(r["downloads"]), "bytes": num(r["bytes"])} for r in rows]


def by_week(start, end):
    """Weeks start on Monday; the first and last may be partial and say so."""
    rows = bq("""
SELECT DATE_TRUNC(day, WEEK(MONDAY)) AS key, SUM(weight) AS downloads, COUNT(DISTINCT day) AS days
FROM r WHERE NOT bot GROUP BY 1 ORDER BY 1""", start, end)
    return [{"key": r["key"], "downloads": num(r["downloads"]), "days": num(r["days"])} for r in rows]


def firestore_cumulative(site_doc, until):
    """Sum of a site's Firestore DailyStats from the start (2022-08-02) up to `until`.

    Firestore days are UTC and include bots; the report labels them as such.
    """
    token = subprocess.run(["gcloud", "auth", "print-access-token"],
                           check=True, capture_output=True, text=True).stdout.strip()
    # A server-side SUM with this filter needs a composite index that does not
    # exist; creating one is a production change, and a site has only ~1,500
    # daily documents, so they are read back and summed here.
    url = (f"https://firestore.googleapis.com/v1/projects/{PROJECT}/databases/(default)/documents/"
           f"RudyMirrorSiteStats/{urllib.request.quote(site_doc)}:runQuery")
    body = {
        "structuredQuery": {
            "from": [{"collectionId": "DailyStats"}],
            "select": {"fields": [{"fieldPath": "Time"}, {"fieldPath": "Count"}, {"fieldPath": "Size"}]},
            "where": {"fieldFilter": {
                "field": {"fieldPath": "Time"}, "op": "LESS_THAN",
                "value": {"timestampValue": f"{until.isoformat()}T00:00:00Z"}}},
        }
    }
    req = urllib.request.Request(url, data=json.dumps(body).encode(), method="POST",
                                 headers={"Authorization": f"Bearer {token}",
                                          "Content-Type": "application/json"})
    with urllib.request.urlopen(req) as resp:
        rows = [r["document"]["fields"] for r in json.load(resp) if "document" in r]

    def val(f, name):
        v = f.get(name, {})
        return num(v.get("integerValue", v.get("doubleValue", 0)))
    first = min((f["Time"]["timestampValue"][:10] for f in rows if "Time" in f), default=None)
    return {
        "downloads": sum(val(f, "Count") for f in rows),
        "bytes": sum(val(f, "Size") for f in rows),
        "since": first,
    }


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    period = sys.argv[1]
    start, end = period_range(period)
    global DOWNSTREAMS_REV, DOWNSTREAMS
    DOWNSTREAMS_REV, DOWNSTREAMS = load_downstreams()
    today = datetime.datetime.now(TAIPEI).date()
    partial = end > today
    if partial:
        if today <= start:
            sys.exit(f"{period} has no whole day yet")
        # Stop before today, whose redirects are still coming in, so every
        # figure (the weekly average above all) covers whole days that have
        # passed rather than the whole period.
        end = today
        print(f"warning: {period} has not ended yet; numbers are partial, through "
              f"{end - datetime.timedelta(days=1)}", file=sys.stderr)
    with open(os.path.join(HERE, "sites.json")) as f:
        sites = json.load(f)

    prev = previous_period(period)
    prev_start, prev_end = period_range(prev)

    # Only mirrors that served downloads this period are listed: a zero row
    # credits no one.
    site_rows = breakdown("site", start, end)
    for r in site_rows:
        conf = sites.get(r["key"], {})
        r["key"] = conf.get("display", r["key"]) if conf.get("consented") else "志工鏡像站"
        if conf.get("consented"):
            r["url"] = conf.get("url")
        if conf.get("platform"):
            r["platform"] = conf["platform"]
        if conf.get("firestore"):
            r["cumulative"] = firestore_cumulative(conf["firestore"], end)

    t = totals(start, end)
    # Registered apps carry the name their developer registered; the page
    # names the categories redirects.sql assigns itself.
    names = {e["id"]: e["name"] for e in DOWNSTREAMS}
    app_rows = breakdown("app", start, end)
    for r in app_rows:
        if r["key"] in names:
            r["name"] = names[r["key"]]
    # "dedup" when every record has a client ID, "factor" when none
    # does (before 2026-09-25), "mixed" in between; the page explains each.
    method = "dedup" if t["no_client"] == 0 else "factor" if t["no_client"] == t["redirects"] else "mixed"
    report = {
        "period": period,
        "start": start.isoformat(),
        "end": (end - datetime.timedelta(days=1)).isoformat(),
        "timezone": "Asia/Taipei",
        "generated": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds"),
        "partial": partial,
        "method": method,
        "downstreams_rev": DOWNSTREAMS_REV,
        "totals": t,
        "previous": {"period": prev, **totals(prev_start, prev_end)},
        "by_week": by_week(start, end),
        "by_site": site_rows,
        "by_category": breakdown("category", start, end),
        "by_app": app_rows,
    }
    os.makedirs(OUT_DIR, exist_ok=True)
    path = os.path.join(OUT_DIR, f"{period}.json")
    with open(path, "w") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print(path)
    print(write_index())


def write_index():
    """List every generated period, newest first, for the /reports page."""
    entries = []
    for name in os.listdir(OUT_DIR):
        period = name[:-len(".json")]
        if not name.endswith(".json") or not PERIOD_RE.match(period):
            continue
        with open(os.path.join(OUT_DIR, name)) as f:
            r = json.load(f)
        entries.append({
            "period": r["period"],
            "start": r["start"],
            "end": r["end"],
            "per_week": r["totals"]["per_week"],
            "partial": r["partial"],
        })
    entries.sort(key=lambda e: (e["end"], e["start"]), reverse=True)
    path = os.path.join(OUT_DIR, "index.json")
    with open(path, "w") as f:
        json.dump(entries, f, ensure_ascii=False, indent=2)
        f.write("\n")
    return path


if __name__ == "__main__":
    main()
