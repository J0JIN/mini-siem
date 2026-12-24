const { test, expect } = require("@playwright/test");

// 두 DB가 준비된 API가 127.0.0.1:8080에 떠 있어야 한다.
test("API가 내려준 화면이 정상 상태를 표시한다", async ({ page }) => {
	const problems = [];
	page.on("console", (msg) => {
		// 화면에 아이콘이 없어 Chrome이 스스로 요청하는 favicon의 404는 제외한다.
		if (msg.type() !== "error" || msg.location().url.endsWith("/favicon.ico")) return;
		problems.push(`console: ${msg.text()} ${msg.location().url}`);
	});
	page.on("pageerror", (err) => problems.push(`pageerror: ${err}`));
	page.on("requestfailed", (req) => problems.push(`${req.failure().errorText} ${req.url()}`));
	page.on("response", (res) => {
		if (res.status() >= 400) problems.push(`${res.status()} ${res.url()}`);
	});

	await page.goto("/");
	await expect(page.locator("#health-status")).toHaveText("정상");
	expect(problems).toEqual([]);
});
