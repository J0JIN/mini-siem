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
