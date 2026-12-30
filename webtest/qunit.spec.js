const path = require("node:path");
const { pathToFileURL } = require("node:url");
const { test, expect } = require("@playwright/test");

test("QUnit", async ({ page }) => {
	// 시험 수백 개를 이 테스트 하나에서 돈다. 하나마다 드는 수십 ms가 쌓여 느린 CI에서는 기본 제한(30초)에 닿는다. 멈춘 것이 아니다.
	test.setTimeout(120_000);
	const errors = [];
	page.on("pageerror", (err) => errors.push(String(err)));
	await page.goto(pathToFileURL(path.join(__dirname, "qunit.html")).href);
	// runEnd는 이미 끝난 뒤에 등록해도 호출된다.
	const { status, testCounts } = await page.evaluate(() => new Promise((resolve) => QUnit.on("runEnd", resolve)));
	console.log("QUnit", status, testCounts);
	const report = await page.locator("#qunit").innerText();
	expect(status, report).toBe("passed");
	// 0개 실행과 skip, todo도 실패로 본다.
	expect(testCounts.total, report).toBeGreaterThan(0);
	expect(testCounts.passed, report).toBe(testCounts.total);
	expect(errors).toEqual([]);
});

// 서머타임이 시작되는 날은 23시간이다. 날짜 눈금은 시간을 더해 만들면 그 뒤가 전날 23:00에 놓인다.
// 자정이 없는 날(Africa/Cairo는 00:00에 01:00이 된다)은 그 날의 첫 시각이고, 그 다음 날부터는 다시 자정이다.
for (const [zone, end, days, late] of [["America/New_York", "2026-03-10T05:10:06Z", ["03-04", "03-05", "03-06", "03-07", "03-08", "03-09", "03-10"], ""],
	["Africa/Cairo", "2026-04-27T05:10:06Z", ["04-21", "04-22", "04-23", "04-24", "04-25", "04-26", "04-27"], "04-24"]]) test(`막대그래프의 날짜 눈금은 서머타임이 바뀌어도 그 날의 자정에 놓인다: ${zone}`, async ({ browser }) => {
	const context = await browser.newContext({ timezoneId: zone });
	const page = await context.newPage();
	await page.goto("about:blank");
	for (const file of ["vendor/jquery-4.0.0.min.js", "js/api.js", "js/format.js"]) await page.addScriptTag({ path: path.join(__dirname, "../web/assets", file) });
	const marks = await page.evaluate((end) => {
		const to = Date.parse(end), from = to - 7 * 86400e3, step = 3 * 3600;
		const first = Math.floor(from / 1000 / step) * step * 1000;
		const buckets = Array.from({ length: Math.ceil((to - first) / 1000 / step) }, (_, i) => ({ start: new Date(first + i * step * 1000).toISOString(), count: 1 }));
		const chart = MiniSIEM.format.histogram(null, "");
		$("body").append(chart.$el);
		chart.draw({ interval_seconds: step, buckets }, new Date(from).toISOString(), new Date(to).toISOString());
		const width = buckets.length * step * 1000;
		return chart.$el.find(".histogram-ticks span").map(function () {
			const at = new Date(Math.round((first + parseFloat(this.style.left) / 100 * width) / 60000) * 60000);
			return [[this.dataset.text, String(at.getMonth() + 1).padStart(2, "0") + "-" + String(at.getDate()).padStart(2, "0"), at.getHours() * 60 + at.getMinutes()]];
		}).get();
	}, end);
	// 서머타임이 시작되는 날과 그 뒤의 날도 빠지지 않고 자정이다.
	expect(marks.map(([text]) => text)).toEqual(days);
	for (const [text, day, minutes] of marks) expect([text, minutes], text).toEqual([day, text === late ? 60 : 0]);
	await context.close();
});

// mask로 그린 아이콘은 forced-colors에서 바탕을 정해 주지 않으면 보이지 않는다.
test("mask로 그리는 아이콘은 모두 forced-colors 규칙에 들어 있다", () => {
	const css = require("node:fs").readFileSync(path.join(__dirname, "../web/assets/css/app.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
	const forced = css.slice(css.indexOf("@media (forced-colors: active)"));
	const [, kept] = forced.match(/([^{}]*)\{[^{}]*forced-color-adjust: none/);
	const list = (text) => text.split(",").map((selector) => selector.trim());
	const masked = [...css.matchAll(/([^{}]+)\{[^{}]*\bmask:/g)].flatMap((rule) => list(rule[1]));
	expect(masked.length).toBeGreaterThan(5);
	expect(masked.filter((selector) => !list(kept).includes(selector))).toEqual([]);
});
