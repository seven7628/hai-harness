<!--
visual-ui reference · Maps (offline schematic / geo charts)
Read this file when the answer is a map: where things are, routes, values per region.
Every snippet is self-contained: copy it, then replace the content.
-->

# Maps (offline)

The frame has **no network** (CSP `default-src 'none'`): there are no map tiles, no geocoding, no
GeoJSON fetch, no satellite view. A map here is an SVG you draw yourself. What works well:

| The ask | Shape | Notes |
|---|---|---|
| where things are · compare places | **dot map on the world outline** | lat/lon → equirectangular projection (below) |
| routes between places | **arcs on the world outline** | label endpoints; say if a route is implied |
| values per region (rough) | **bubble map** (sized dots + value) | only with real numbers; name the source |
| a city / office / floor | **schematic map** (custom SVG) | draw the layout you actually know — it is a diagram |
| street map, traffic, pan/zoom tiles | **cannot** | say so; offer a schematic map, a link, or an Open Artifact |

## Starter: world outline + pins

`viewBox="0 0 360 180"` is equirectangular: `x = lon + 180`, `y = 90 - lat` (longitude −180..180,
latitude 90..−90). The `<path>` below is a simplified world land outline (public-domain Natural Earth
110m, ~44 land polygons, simplified to ~6.6 KB). **Copy it once; do not re-derive it.**

```html
<div class="hai-card map">
  <div class="head"><h3>交付点分布</h3><span class="stamp">示例数据</span></div>
  <svg viewBox="0 0 360 180" role="img" aria-label="世界地图：5 个交付点，集中在东亚、欧洲与北美">
    <path class="land" d="M134.8 168.0L136.7 170.0 125.8 170.6 134.8 168.0ZM111.5 161.0L108.9 162.5 105.0 161.7 109.7 158.9 111.5 161.0ZM121.4 154.2L114.3 158.0 119.2 163.7 102.8 166.7 106.3 167.9 102.0 169.2 121.8 173.2 151.5 170.3 144.2 168.3 162.5 165.1 173.1 160.9 207.1 160.5 213.9 158.5 218.6 159.8 234.5 155.8 248.9 157.9 247.9 161.9 249.9 162.3 268.0 156.2 299.8 157.3 315.1 155.3 351.2 161.7 343.6 166.2 347.0 168.8 339.8 170.9 360 174.7 360 180 0 180 0.9 174.1 36.9 175.0 26.4 173.7 27.1 172.0 23.2 171.1 33.6 170.3 21.6 166.9 28.7 167.4 44.8 164.3 79.9 164.9 76.3 162.6 105.1 163.9 112.6 162.5 112.3 157.3 122.8 153.5 121.4 154.2ZM112.2 143.8L115.0 144.7 110.8 145.5 105.3 142.8 112.2 143.8ZM325.4 130.8L328.3 130.9 327.9 133.2 326.0 133.5 325.4 130.8ZM353.0 130.9L353.1 133.9 349.3 136.6 346.7 136.2 353.0 130.9ZM354.6 126.2L358.5 127.7 355.2 131.7 352.6 124.5 354.6 126.2ZM230.1 103.6L227.1 114.9 224.0 115.0 224.4 106.2 229.2 102.0 230.1 103.6ZM323.6 103.8L333.1 116.1 330.0 127.4 326.3 129.0 320.6 128.0 318.2 124.4 316.8 125.3 317.8 122.9 316.0 124.9 311.3 121.5 298.0 125.1 295.0 124.2 294.1 111.8 300.9 109.7 305.7 104.2 309.6 105.0 312.4 101.1 316.5 101.9 315.5 105.0 320.2 107.7 322.5 100.7 323.6 103.8ZM288.6 96.8L295.7 98.4 285.4 96.9 288.6 96.8ZM314.1 91.2L315.5 93.4 318.3 91.7 324.6 93.9 330.7 100.6 324.7 97.6 322.6 99.3 317.6 98.4 317.9 95.4 313.0 94.1 312.0 92.8 313.7 92.2 310.5 90.9 314.1 91.2ZM305.2 88.6L300.2 89.8 300.9 91.4 303.3 90.6 301.5 91.9 303.2 95.3 301.0 92.6 299.4 95.4 300.0 89.4 305.2 88.6ZM285.8 95.9L282.6 94.2 275.3 84.5 283.8 89.9 285.8 95.9ZM297.9 88.2L299.0 89.1 296.1 94.0 290.2 92.9 289.1 90.5 289.7 88.0 296.7 83.1 299.2 84.6 297.9 88.2ZM306.4 81.6L305.4 84.4 303.6 82.2 301.9 82.8 305.4 80.2 306.4 81.6ZM301.3 71.5L301.7 75.7 304.1 77.5 300.1 75.0 301.3 71.5ZM107.4 70.1L111.7 71.4 105.5 71.7 107.4 70.1ZM100.3 67.2L105.8 69.7 95.0 68.1 100.3 67.2ZM321.0 52.9L315.8 56.5 311.0 56.1 310.2 58.6 309.4 56.7 315.7 54.5 321.4 48.6 321.0 52.9ZM323.9 45.8L325.5 46.7 320.0 48.4 322.0 44.4 323.9 45.8ZM123.9 39.3L126.9 43.3 120.7 42.4 123.9 39.3ZM323.6 39.3L324.7 41.0 323.2 40.7 323.5 43.9 322.1 44.0 322.2 35.8 323.6 39.3ZM173.2 37.7L170.0 38.2 170.3 36.1 173.3 34.8 173.2 37.7ZM177.0 31.4L176.9 34.0 181.4 38.7 174.8 40.0 177.1 36.0 173.9 33.2 177.0 31.4ZM94.8 24.3L99.9 26.3 92.8 26.5 94.8 24.3ZM165.5 23.5L166.4 24.9 161.3 26.5 155.7 24.4 165.5 23.5ZM5.0 23.4L10.1 24.0 7.0 25.7 1.3 23.9 0 25.0 0 21.0 5.0 23.4ZM89.5 20.5L92.6 22.8 94.5 20.1 97.4 20.3 98.7 22.4 86.8 28.0 85.3 31.1 87.7 32.9 97.7 34.9 100.1 38.8 101.4 37.4 100.2 35.3 103.5 33.5 101.5 31.2 101.9 27.7 106.2 27.6 110.4 28.9 112.4 31.8 115.4 29.7 124.3 37.9 113.6 39.8 108.9 43.2 114.9 40.8 115.5 43.8 120.2 44.1 114.6 46.5 115.6 44.7 112.9 44.9 109.3 47.0 110.0 48.4 104.5 50.5 104.1 52.8 103.7 50.8 104.3 54.4 98.7 58.6 99.6 64.8 95.9 59.9 83.4 61.7 82.1 67.6 83.7 70.7 88.0 71.3 92.9 68.5 91.1 74.1 96.6 74.7 96.2 78.9 98.6 81.2 103.2 81.4 108.2 77.6 108.3 80.9 110.1 77.8 111.8 79.4 118.1 79.3 122.9 84.0 128.7 85.8 129.6 90.1 140.0 92.9 145.3 97.3 141.3 103.1 139.1 111.9 132.4 114.9 126.2 124.4 121.6 123.9 123.2 126.9 114.9 131.1 116.5 132.6 112.7 135.6 114.0 138.1 109.0 143.8 105.1 142.3 105.9 136.9 104.4 136.6 107.3 132.4 105.7 133.2 109.8 109.8 104.0 104.6 98.8 96.1 100.2 92.7 99.1 91.1 102.9 86.2 101.8 81.7 99.1 82.8 92.5 76.7 76.5 71.7 65.2 58.2 70.6 66.8 67.8 65.3 55.6 49.7 55.3 41.8 57.4 42.9 57.2 41.0 52.6 39.2 45.9 31.9 32.9 29.1 28.3 30.8 29.4 28.7 21.6 34.0 15.2 35.6 23.0 31.1 18.0 31.3 13.9 28.5 19.2 25.2 11.9 24.3 18.3 23.9 13.2 21.6 23.4 18.6 43.5 21.1 51.9 19.5 71.1 22.6 73.8 21.2 83.9 22.7 85.8 20.9 83.5 19.9 84.8 18.1 89.5 20.5ZM65.8 16.9L71.8 18.3 73.5 16.9 78.9 20.4 66.7 21.5 62.7 20.0 67.6 19.6 60.6 18.4 65.8 16.9ZM93.4 16.8L107.8 18.4 118.1 23.1 116.1 25.0 112.0 23.7 115.3 26.6 111.2 26.3 113.8 28.1 102.3 25.8 107.1 22.3 90.1 18.8 90.6 16.9 93.4 16.8ZM79.6 16.2L82.6 16.2 83.3 18.3 77.5 17.5 79.6 16.2ZM86.8 17.2L84.0 16.6 89.5 16.1 86.8 17.2ZM59.5 18.6L54.1 18.1 55.1 15.7 64.5 16.5 59.5 18.6ZM81.5 13.3L81.8 15 77.5 14.4 81.5 13.3ZM71.8 13.8L74.3 14.5 62.3 14.8 71.8 13.8ZM237.5 19.3L231.5 18.0 235.6 14.9 248.9 13.5 238.5 15.7 235.4 17.6 237.5 19.3ZM85.3 12.9L100.2 15.1 90.2 15.5 82.9 13.2 85.3 12.9ZM287.0 13.0L294.1 14.2 289.4 15.8 307.0 16.4 311.3 19.2 320.5 17.2 349.6 21.3 355.7 20.1 360 21.0 360 25.0 357.4 25.4 359.2 27.7 343.5 30.1 342.1 35.1 336.8 39.0 335.9 33.2 344.5 27.4 340.1 29.5 336.7 28.6 335.0 30.9 322.2 31.0 315.1 35.3 319.9 35.8 321.4 37.8 318.2 43.7 307.5 50.2 309.1 54.9 306.5 55.6 305.3 50.4 301.1 51.1 301.6 49.1 298.0 50.8 298.9 52.6 302.4 52.5 299.2 55.1 301.9 58.3 301.7 61.8 295.9 67.2 285.9 70.2 289.3 76.6 285.2 81.4 280.1 76.6 279.2 80.8 284.2 88.7 278.3 82.2 277.2 73.1 274.2 74.0 271.4 67.2 267.0 68.5 260.3 74.1 259.9 79.6 257.5 82.0 252.6 68.6 250.5 69.1 246.4 64.6 237.4 64.3 228.0 60.0 231.8 66.0 236.4 63.6 239.8 67.7 235.3 72.8 223.5 77.4 214.9 60.5 213.9 62.4 212.4 60.1 222.7 78.3 224.6 79.6 231.1 78.0 231.0 79.4 227.7 85.8 219.2 94.7 220.8 104.7 214.8 109.8 215.6 113.7 212.6 115.7 212.2 118.8 205.8 123.9 198.4 124.1 191.8 108.1 193.7 100.7 188.8 91.1 189.4 86.3 184.3 83.7 171.0 85.2 163.4 77.8 163.0 68.1 174.1 54.2 189.5 52.6 191.1 53.1 190.3 56.2 199.1 59.7 201.5 57.2 213.8 59.0 216.2 53.3 207.6 53.3 206.2 50.5 213.5 48.0 221.7 48.0 216.7 44.8 219.1 42.7 213.9 45.6 210.7 43.4 207.7 47.4 208.8 48.9 202.6 49.7 204.0 52.3 202.5 53.6 199.5 48.3 193.1 44.3 192.6 45.9 198.5 49.8 196.9 49.6 196.1 52.0 188.9 45.6 183.1 46.9 177.9 53.3 171.1 53.1 170.6 47.0 178.6 46.0 178.8 44.0 175.4 41.3 188.1 36.5 188.5 32.9 190.6 32.3 190.9 36.0 199.7 35.6 201.6 32.6 204.1 33.0 203.3 30.8 209.1 30.0 201.3 29.3 201.5 26.8 205.4 24.9 202.2 24.3 197.8 27.3 198.8 29.9 195.9 33.9 192.9 34.6 190.4 30.5 185.7 31.4 185.0 28.0 204.5 19.0 221.1 22.5 213.2 23.4 217.0 26.2 223.9 23.9 223.5 21.4 226.3 21.7 226.3 23.3 233.7 21.1 239.9 21.7 240.6 20.1 248.5 21.9 246.7 19.0 252.6 17.2 252.4 23.8 255.1 22.2 253.1 18.6 254.7 17.2 256.4 18.8 261.5 18.2 260.5 16.4 267.2 14.9 287.0 13.0ZM198.3 10.3L201.5 11.0 195.9 13.2 190.4 10.3 198.3 10.3ZM205.4 9.6L207.4 9.9 197.4 9.7 205.4 9.6ZM279.9 11.1L271.2 9.7 275.9 8.7 279.9 11.1ZM93.0 10.3L89.2 11.8 83.3 9.8 87.6 8.7 93.0 10.3ZM111.5 6.9L118.2 7.4 103.1 10.7 104.6 11.5 99.4 13.8 90.5 13.5 95.0 12.5 92.0 11.6 94.9 10.7 93.1 9.7 98.2 9.5 88.4 8.1 111.5 6.9ZM152.9 6.5L159.2 7.3 148.1 7.8 167.8 8.7 160.0 9.8 162.3 9.9 160.3 11.2 161.5 13.0 158.3 13.4 160.6 15.7 155.2 17.7 158.2 19.3 153.6 19.8 157.7 19.9 140.2 24.5 136.6 29.9 128.4 26.4 126.0 22.8 129.1 20.1 125.3 20.4 128.6 19.4 124.2 18.3 125.3 17.4 121.4 14.5 106.7 12.0 117.3 8.2 152.9 6.5Z" />
    <g id="pins"></g>
  </svg>
  <ul class="legend" id="legend"></ul>
</div>
<style>
  .map { padding: 14px 16px; }
  .head { display: flex; align-items: baseline; justify-content: space-between; margin-bottom: 8px; }
  .head h3 { margin: 0; font-size: 15px; font-weight: 600; }
  .stamp { font-size: 11px; color: var(--hai-text-2); }
  svg.map { display: block; width: 100%; height: auto; background: var(--hai-bg); border-radius: 8px; }
  .land { fill: var(--hai-line); fill-opacity: .55; stroke: var(--hai-line); stroke-width: .4; }
  .pin { fill: var(--hai-accent); stroke: var(--hai-bg); stroke-width: .8; }
  .label { font-size: 6px; fill: var(--hai-text); paint-order: stroke;
           stroke: var(--hai-bg); stroke-width: 1.2px; }
  .legend { list-style: none; margin: 8px 0 0; padding: 0; display: grid; gap: 4px;
            font-size: 12px; color: var(--hai-text-2); font-variant-numeric: tabular-nums; }
</style>
<script>
(function () {
  var POINTS = [
    { name: '上海', lat: 31.2, lon: 121.5, value: 42 },
    { name: '深圳', lat: 22.5, lon: 114.1, value: 28 },
    { name: '新加坡', lat: 1.35, lon: 103.8, value: 12 },
    { name: '柏林', lat: 52.5, lon: 13.4, value: 9 },
    { name: '纽约', lat: 40.7, lon: -74.0, value: 18 }
  ];
  var NS = 'http://www.w3.org/2000/svg';
  var pins = document.getElementById('pins');
  var legend = document.getElementById('legend');
  function xy(lat, lon) { return { x: lon + 180, y: 90 - lat }; }
  var max = Math.max.apply(null, POINTS.map(function (p) { return p.value; }).concat([1]));
  POINTS.forEach(function (p) {
    var q = xy(p.lat, p.lon);
    var r = 2 + 4 * Math.sqrt(p.value / max);
    var c = document.createElementNS(NS, 'circle');
    c.setAttribute('class', 'pin');
    c.setAttribute('cx', q.x); c.setAttribute('cy', q.y); c.setAttribute('r', r);
    var title = document.createElementNS(NS, 'title');
    title.textContent = p.name + '：' + p.value;
    c.appendChild(title);
    pins.appendChild(c);
    var t = document.createElementNS(NS, 'text');
    t.setAttribute('class', 'label');
    t.setAttribute('x', q.x + r + 1); t.setAttribute('y', q.y + 2);
    t.textContent = p.name;
    pins.appendChild(t);
    var li = document.createElement('li');
    li.textContent = p.name + ' · ' + p.value;
    legend.appendChild(li);
  });
})();
</script>
```

Rules that keep a map honest:

- **A marker with a number needs a readable encoding**: either an inline label or the list beside the
  map (above). Size/colour alone is not readable, and colour alone fails colour-blind readers.
- **No invented positions.** Use real coordinates (from data the conversation has) or mark the set as
  approximate ("示意位置").
- **Text ≥ 6 viewBox units** (≈ 12 px rendered); labels get `paint-order: stroke` + canvas stroke so
  they stay legible over land.
- **Do not put controls on a static map.** If a pin is clickable (`window.hai.sendPrompt`), also give
  the same choice as a plain list of rows — an SVG `<circle>` is not keyboard-reachable without
  `tabindex`/`role`, and a list is easier to read anyway.
- **Antimeridian**: if a route crosses ±180, drop the route rather than drawing a line across the map.

## Routes

Quadratic Bézier lifted upward proportionally to distance:

```js
function arc(xy, a, b) {
  var p = xy(a.lat, a.lon), q = xy(b.lat, b.lon);
  var dx = q.x - p.x, dy = q.y - p.y, d = Math.hypot(dx, dy);
  var mx = (p.x + q.x) / 2, my = (p.y + q.y) / 2 - d * 0.18;
  return 'M' + p.x + ' ' + p.y + ' Q' + mx + ' ' + my + ' ' + q.x + ' ' + q.y;
}
```

Draw with `fill:none; stroke:var(--hai-accent); stroke-width:.8` (solid = confirmed) and
`stroke-dasharray:2 1.5` (dashed = implied/planned) — and say which is which in the legend.

## Schematic maps (city / office / floor)

When the map is a diagram of a space you know (an office, a campus, a pipeline of places), do **not**
fake geography: draw a labelled plan (rectangles + lines, `role="img"` + an `aria-label` that walks
the plan in words), put names inside the shapes, and follow the diagram rules: ≤ ~8 labelled boxes,
labels ≥ 12 px, no invented adjacency.

## What you cannot do here

- **Street tiles / satellite / pan-zoom map**: blocked by the offline CSP. Say it plainly and offer a
  link (e.g. `https://www.openstreetmap.org/?mlat=…&mlon=…#map=12/…` via `window.hai.openLink`) or an
  Open Artifact `page` the reader can keep.
- **Geocoding an address**: no lookup service. Ask for coordinates, or place an approximate labelled
  city dot and mark it approximate.
- **Live data** (weather, traffic, current prices): no network — chart only numbers the conversation
  already has, or a labelled sample.
