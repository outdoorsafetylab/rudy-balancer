-- One row per redirect in [@start, @end) (Asia/Taipei calendar days), with
-- the User-Agent and file already classified. Every report query reads this
-- CTE, so the classification rules live in exactly one place; apps that name
-- themselves in the User-Agent come from config/downstreams.yaml.
--
-- A redirect is not a download: some apps hit rudymap.tw several times per
-- file. Report queries count SUM(weight). Each record carries the quarter's
-- anonymous client ID (HMAC of IP and User-Agent, rudy-balancer#19), so a
-- download is one client fetching one file: a record within DOWNLOAD_GAP of
-- the same client's previous record of that file adds nothing.
--
-- Parameters: @start DATE, @end DATE (exclusive); @ua_prefixes and @ua_ids,
-- parallel ARRAY<STRING>s from rudy-balancer's config/downstreams.yaml
-- (generate.py): a User-Agent starting with @ua_prefixes[i] is app @ua_ids[i].
WITH raw AS (
  SELECT
    DATE(timestamp, 'Asia/Taipei') AS day,
    jsonPayload.sitename AS site,
    jsonPayload.file AS file,
    NULLIF(jsonPayload.client, '') AS client,
    timestamp AS ts,
    jsonPayload.size AS size,
    NULLIF(jsonPayload.country, '') AS country,
    IFNULL(jsonPayload.useragent, '') AS ua
  FROM `rudymap.rudymap_file_redirect.run_googleapis_com_stderr`
  WHERE jsonPayload.method = 'GET'
    -- The alpha and retired balancers log into the same table.
    AND resource.labels.service_name = 'rubymap'
    -- Our own tools, not hikers: the balancer move check (2026-10-19), balancer
    -- reviews and verifications, and the rudy-tiles build and its checks.
    AND NOT REGEXP_CONTAINS(IFNULL(jsonPayload.useragent, ''), r'^rudy-(move|balancer|tiles)-')
    -- Partition pruning: widen by a day on each side, then cut on the local date.
    AND timestamp >= TIMESTAMP(DATE_SUB(@start, INTERVAL 1 DAY))
    AND timestamp < TIMESTAMP(DATE_ADD(@end, INTERVAL 1 DAY))
)
, per_client_day AS (
  -- How many different files one User-Agent fetched from one country that
  -- day. A hiker fetches a map and its style; a crawler dressed as a browser
  -- fetches everything, Windows installers included (2026-Q2: 329 downloads,
  -- 2026-Q3: 494, from six countries, never from Taiwan).
  SELECT *, COUNT(DISTINCT file) OVER (PARTITION BY day, country, ua) AS day_files,
    -- Seconds since this client last fetched this file, read before the
    -- cut to [@start, @end) so a download spanning midnight counts once.
    IF(client IS NULL, NULL,
       TIMESTAMP_DIFF(ts, LAG(ts) OVER (PARTITION BY client, file ORDER BY ts), SECOND)) AS gap,
    -- The registered app this User-Agent names, if any. rudy-balancer's tests
    -- keep the prefixes from overlapping; if two ever matched, this scalar
    -- subquery would fail the query rather than pick one.
    (SELECT @ua_ids[OFFSET(o)] FROM UNNEST(@ua_prefixes) AS p WITH OFFSET o
     WHERE STARTS_WITH(ua, p)) AS registered
  FROM raw
)
, classified AS (
SELECT
  day,
  client,
  gap,
  -- 綠野遊蹤's okhttp requests check the file before (or instead of) the
  -- download it makes as Green Tracks (rudy-balancer#21).
  STARTS_WITH(ua, 'okhttp/') AS okhttp,
  site,
  file,
  size,
  country,
  -- The iOS 13.2.3 Safari UA is a crawler's fixed disguise: it fetches every
  -- file, Garmin .exe installers included, from a dozen countries and never
  -- from Taiwan (2026-04..09).
  REGEXP_CONTAINS(ua, r'(?i)bot\b|bot/|crawler|spider|facebookexternalhit|meta-externalagent|AIWebIndex|^python-|^Python-urllib|^curl/|^Wget/|^Go-http-client|^colly|^Scrapy|HeadlessChrome|Google-Lens|iPhone OS 13_2_3 like Mac OS X.*Version/13\.0\.3 ')
    -- Any UA that fetched 12 or more different files from abroad in one day.
    -- Taiwan is exempt: a hiker at home may well take the whole set. So is a
    -- record with no country: nothing says it came from abroad.
    OR (country IS NOT NULL AND country != 'TW' AND day_files >= 12) AS bot,
  CASE
    -- Formats only one app can open say which app it is, whatever the UA.
    WHEN STARTS_WITH(file, 'carto_') THEN 'carto'
    WHEN REGEXP_CONTAINS(file, r'_locus(_style)?\.zip$') THEN 'locus'
    WHEN REGEXP_CONTAINS(file, r'\.img\.zip$|\.gmap\.zip$|\.exe$') THEN 'garmin'
    -- iOS puts the executable name first. 山林日誌's bundle is
    -- com.ccmedia.taiwantopo (App Store lookup, id1450064785). Folded into
    -- 'other': its main map downloads skip rudymap.tw, so only the extra
    -- layers show up here and a slice of its own would understate it.
    WHEN STARTS_WITH(ua, 'TaiwanTopo/') THEN 'other'
    -- Inferred, not confirmed: 88% of qtvtm downloads are carto_*.cpkg.
    WHEN STARTS_WITH(ua, 'qtvtm/') THEN 'carto'
    -- 綠野遊蹤 fetches each file as okhttp, okhttp, Green Tracks, okhttp
    -- within seconds from the same client (request logs, 2026-09); the
    -- okhttp/Green Tracks ratio has held at 3.0–3.4 every month since 2025-09.
    -- The registry refuses library defaults like okhttp/, so this stays here.
    WHEN STARTS_WITH(ua, 'okhttp/') THEN 'gts'
    -- Every app registered in rudy-balancer's config/downstreams.yaml.
    WHEN registered IS NOT NULL THEN registered
    -- A real browser never sends the bare token; 88% of these fetch carto_*.
    WHEN ua = 'Mozilla/5.0' THEN 'undisclosed_mozilla'
    WHEN STARTS_WITH(ua, 'Mozilla/') THEN 'browser'
    WHEN STARTS_WITH(ua, 'Dalvik/') THEN 'undisclosed_dalvik'
    WHEN STARTS_WITH(ua, 'AndroidDownloadManager/') THEN 'undisclosed_dlmanager'
    WHEN STARTS_WITH(ua, 'Dart/') THEN 'undisclosed_dart'
    -- Flutter's default iOS executable name; says nothing about the app.
    WHEN STARTS_WITH(ua, 'Runner/') THEN 'undisclosed_runner'
    -- iOS puts the executable name in front of CFNetwork on its own.
    WHEN REGEXP_CONTAINS(ua, r'CFNetwork/') THEN 'ios_other'
    ELSE 'other'
  END AS app,
  CASE
    WHEN REGEXP_CONTAINS(file, r'\.exe$') THEN 'installer'
    WHEN REGEXP_CONTAINS(file, r'\.pdf$') THEN 'legend'
    WHEN REGEXP_CONTAINS(file, r'(?i)hgt|carto_dem') THEN 'dem'
    WHEN REGEXP_CONTAINS(file, r'(?i)style|carto_style') THEN 'style'
    WHEN REGEXP_CONTAINS(file, r'\.poi\.zip$') THEN 'poi'
    WHEN REGEXP_CONTAINS(file, r'\.map\.zip$|\.img\.zip$|\.gmap\.zip$|carto_map') THEN 'map'
    -- Map + style + DEM bundles: TOPO_Rudy.zip, TOPO_Lite.zip, *_locus.zip, carto_all/upgrade.
    ELSE 'bundle'
  END AS category
FROM per_client_day
WHERE day >= @start AND day < @end
)
SELECT
  * EXCEPT (okhttp),
  -- One per 綠野遊蹤 update check: listed apart, not counted as a download.
  client IS NOT NULL AND NOT bot AND app = 'gts' AND okhttp
    AND (gap IS NULL OR gap > 600) AS gts_check,
  CASE
    WHEN bot THEN 1
    WHEN client IS NOT NULL THEN
      IF(app = 'gts' AND okhttp, 0, IF(gap IS NULL OR gap > 600, 1, 0))
    -- Records before rudy-balancer#22 (2026-09-25) have no client ID. They keep
    -- the redirect records per download measured from Cloud Run request logs
    -- over 2026-08-31 to 2026-09-30 by the same 10-minute rule, with the
    -- client address in place of the ID, so earlier periods keep their numbers.
    WHEN app = 'gts' THEN 1 / 4.94
    WHEN app = 'undisclosed_dalvik' THEN 1 / 1.51
    WHEN app = 'garmin' THEN 1 / 1.10
    WHEN app = 'browser' THEN 1 / 1.29
    WHEN app = 'wadi' THEN 1 / 1.14
    WHEN app = 'locus' THEN 1 / 1.26
    WHEN app = 'other' THEN 1 / 1.15
    ELSE 1
  END AS weight
FROM classified
