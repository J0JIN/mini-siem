const path = require("node:path");
const { pathToFileURL } = require("node:url");
const { test, expect } = require("@playwright/test");

test("QUnit", async ({ page }) => {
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
