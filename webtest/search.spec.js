const { randomUUID } = require("node:crypto");
const { readFile } = require("node:fs/promises");
const { test, expect } = require("@playwright/test");

// 실제 API와 DB에 합성 이벤트를 넣는다. source가 실행마다 달라 다른 데이터가 있어도 결과가 같다.
// 기본 탐지 규칙(severity 5, 로그인 실패, 악성코드 차단)에 걸리는 값은 쓰지 않는다.
const source = "e2e-" + randomUUID();
const at = new Date(Date.now() - 10 * 60 * 1000);
const HTML = `<img src=x onerror="window.xss=1"><script>window.xss=1</script>`;
const BIG = "9007199254740993"; // 2^53 + 1

function event(fields) {
	return { timestamp: at.toISOString(), source_type: "application", source, severity: 2, message: "e2e filler", ...fields };
}

// JSON.stringify는 2^53을 넘는 수를 쓸 수 없어 문자열로 넣고 따옴표를 벗긴다.
const special = JSON.stringify(event({
	timestamp: new Date(at.getTime() + 1000).toISOString(),
	source_type: `q"uo\\te`, host: "호스트 1", severity: 4, category: "AND", action: HTML, message: `e2e special ${HTML}`,
	src_ip: "192.0.2.10", dst_ip: "2001:db8::a", username: `kim "k" \\ | stats count\n<b>`, process_name: "tab\there", event_code: "nul\u0000end",
	tags: ["tag one", `<i>"`],
	attributes: {
		port: 443, ratio: 0.1, small: 1e-7, large: 1.5e300, whole: 2.0, negative: -5, big: "BIG", max: "MAX", yes: true, no: false,
		digits: "00443", text: `a "b" \\ c`, html: HTML, 한글: "값", "dotted.key": "d", nested: { deep: { id: 7 } },
		list: [1, "a"], "공백 키": "x", empty: "",
	},
})).replace('"BIG"', BIG).replace('"MAX"', "18446744073709551615");

test.beforeAll(async ({ request }) => {
	const lines = [special];
	for (let i = 0; i < 120; i++) lines.push(JSON.stringify(event({ src_ip: `198.51.100.${i % 3}` }))); // 모두 같은 시각
	const res = await request.post("/api/v1/events/bulk", {
		headers: { "Content-Type": "application/x-ndjson", Authorization: "Bearer " + process.env.MINISIEM_INGEST_TOKEN }, data: lines.join("\n"),
	});
	expect(await res.json()).toMatchObject({ accepted: 121, rejected: 0 });
});

let problems;
test.beforeEach(({ page }) => {
	problems = [];
	page.on("pageerror", (err) => problems.push(String(err)));
});
test.afterEach(async ({ page }) => {
	expect(problems).toEqual([]);
	expect(await page.evaluate(() => window.xss)).toBeUndefined();
});

const status = (page) => page.locator("#search-status");
const rows = (page) => page.locator("#search-table tbody tr");

async function openSearch(page, query, params = {}) {
	await page.goto("/#/search?" + new URLSearchParams({ q: query, range: "1h", ...params }));
	await expect(status(page)).toHaveText(/^이벤트 [\d,]+건/);
}

// 페이지 이동은 결과 요약 줄과 결과 아래에 한 벌씩 있다. 아래의 것이다.
const pagerButton = (page, name) => page.locator(".search-list .pager").getByRole("button", { name });

async function search(page, query) {
	await page.getByLabel("검색식").fill(query);
	await page.getByRole("button", { name: "검색", exact: true }).click();
}

async function expectNoSideScroll(page) {
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
}

for (const [name, viewport] of Object.entries({
	desktop: { width: 1280, height: 800 },
	mobile: { width: 375, height: 812 },
})) {
	test.describe(name, () => {
		test.use({ viewport });

		test("검색하고, 페이지를 넘기고, 상세를 열고, 값으로 조건을 더한다", async ({ page }) => {
			await page.goto("/");
			await expect(page.locator("#health-status")).toHaveText("정상");
			await expect(page.locator("#app-nav a[aria-current]")).toHaveText("Overview");
			await page.getByRole("link", { name: "Search", exact: true }).click();
			await expect(page.locator("#app-nav a[aria-current]")).toHaveText("Search");
			await page.getByLabel("기간").selectOption("4h");
			await search(page, `source=${source}`);
			await expect(status(page)).toHaveText(/^이벤트 121건 중 1~100번째 · [\d,]+ms$/);
			await expect(page.locator("#time-range")).toHaveText(/^\d{4}-.+ ~ \d{4}-.+ \(UTC[+-]\d\d:\d\d\)$/);
			await expect(rows(page)).toHaveCount(100);
			await expect(page.locator(".histogram-bars > div")).not.toHaveCount(0);
			await expectNoSideScroll(page);

			await pagerButton(page, "다음").click();
			await expect(status(page)).toHaveText(/중 101~121번째/);
			await expect(status(page)).toBeFocused();
			await expect(rows(page)).toHaveCount(21);
			await expect(pagerButton(page, "다음")).toBeDisabled();
			await pagerButton(page, "이전").click();
			await expect(status(page)).toHaveText(/중 1~100번째/);

			await rows(page).first().locator(".time").click();
			const drawer = page.getByRole("dialog");
			await expect(drawer.locator("pre")).toContainText(`"source": "${source}"`);
			await expectNoSideScroll(page);
			await drawer.getByRole("button", { name: "192.0.2.10", exact: true }).click();
			await expect(drawer).toBeHidden();
			await expect(page.getByLabel("검색식")).toHaveValue(`source=${source} src_ip=192.0.2.10`);
			await expect(status(page)).toHaveText(/^이벤트 1건/);

			// 새로고침과 뒤로 가기에서 검색식과 기간이 유지된다.
			await page.reload();
			await expect(status(page)).toHaveText(/^이벤트 1건/);
			await expect(page.getByLabel("기간")).toHaveValue("4h");
			await page.goBack();
			await expect(page.getByLabel("검색식")).toHaveValue(`source=${source}`);
			await expect(status(page)).toHaveText(/^이벤트 121건/);
		});
	});
}

test("상세의 값마다 만든 조건은 그 이벤트를 찾는다", async ({ page }) => {
	test.slow(); // 값마다 상세를 열고 검색한다.
	const base = `source=${source}`;
	await openSearch(page, base);
	const drawer = page.getByRole("dialog");
	const buttons = drawer.locator("#event-body button.value"); // 심각도는 맨 위의 줄에, message는 상자에 있어 목록(dl) 밖이다.
	const name = (el) => el.closest("dd")?.previousElementSibling.textContent ?? (el.closest(".event-message") ? "message" : "severity");
	const open = async () => {
		await rows(page).first().locator(".time").click();
		await expect(drawer.locator("pre")).toBeVisible();
	};
	await open();

	// 누를 수 없는 것은 tenant와, 같은 값을 찾는 조건이 없는 attributes뿐이다.
	const fixed = await drawer.locator("dl span.value").evaluateAll((all) => all.map((el) => el.closest("dd").previousElementSibling.textContent));
	expect(fixed.sort()).toEqual(["attributes.empty", "attributes.list", "attributes.공백 키", "tenant_id"]);

	const count = await buttons.count();
	expect(count).toBe(16 + 1 + 16); // 필드 16개(태그 2개), attributes 16개
	for (let i = 0; i < count; i++) {
		if (i > 0) await open();
		const field = await buttons.nth(i).evaluate(name);
		await buttons.nth(i).click();
		// source는 이미 있는 조건이라 더하지 않는다. ingested_at은 함께 보낸 이벤트가 모두 같다.
		const want = field === "source" || field === "ingested_at" ? /^이벤트 121건/ : /^이벤트 1건/;
		await expect(status(page), field).toHaveText(want);
		if (field !== "source") {
			// 입력란의 값을 고치지 않고 다시 검색해도 같다.
			await page.getByRole("button", { name: "검색", exact: true }).click();
			await expect(status(page), field).toHaveText(want);
			await page.goBack();
			await expect(status(page), field).toHaveText(/^이벤트 121건/);
		}
	}
});

test("HTML은 글자 그대로 보이고, 큰 수는 원문과 같다", async ({ page }) => {
	await openSearch(page, `source=${source} src_ip=192.0.2.10`);
	await expect(rows(page).locator(".cell-message")).toHaveText(`e2e special ${HTML}`);
	await expect(page.locator("#search-facets")).toContainText(HTML);
	await rows(page).first().click();
	const drawer = page.getByRole("dialog");
	await expect(drawer.locator("pre")).toContainText(`"big": ${BIG}`);
	await expect(drawer.locator("pre")).toContainText('"max": 18446744073709551615');
	await expect(drawer.locator("dt", { hasText: /^attributes\.big$/ }).locator("+ dd")).toHaveText(BIG);
	await expect(drawer.locator("dt", { hasText: /^attributes\.html$/ }).locator("+ dd")).toHaveText(HTML);
	await page.keyboard.press("Escape");
	await openSearch(page, `source=${source} | stats count by action`);
	await expect(rows(page)).toHaveCount(2);
	await expect(page.locator("#search-table")).toContainText(HTML);
	await expect(page.locator("#app-root img, #app-root script")).toHaveCount(0);
});

test("같은 시각의 이벤트가 페이지 경계에서 빠지거나 겹치지 않는다", async ({ page }) => {
	await openSearch(page, `source=${source}`);
	await page.getByLabel("페이지 크기").selectOption("50");
	await expect(status(page)).toHaveText(/중 1~50번째/);
	await page.getByText("열 선택").click();
	await page.getByRole("checkbox", { name: "id", exact: true }).check();

	const ids = [];
	for (const range of ["1~50", "51~100", "101~121"]) {
		if (range !== "1~50") await pagerButton(page, "다음").click();
		await expect(status(page)).toHaveText(new RegExp(`중 ${range}번째`));
		ids.push(...await page.locator("#search-table .cell-id").allTextContents());
	}
	expect(ids).toHaveLength(121);
	expect(new Set(ids).size).toBe(121);
});

test("집계의 그룹을 누르면 그 그룹의 이벤트가 나온다", async ({ page }) => {
	await openSearch(page, `source=${source} | stats count by src_ip`);
	await expect(status(page)).toHaveText(/^이벤트 121건 · 그룹 4개/);
	await expect(rows(page).first().locator("td")).toHaveText(["198.51.100.0", "40"]);
	await rows(page).first().getByRole("button").click();
	await expect(page.getByLabel("검색식")).toHaveValue(`source=${source} src_ip=198.51.100.0`);
	await expect(status(page)).toHaveText(/^이벤트 40건/);

	// 값이 없는 그룹도 같은 건수를 낸다.
	await openSearch(page, `source=${source} | stats count by host`);
	await page.getByRole("button", { name: "(값 없음)" }).last().click();
	await expect(status(page)).toHaveText(/^이벤트 120건/);
	await openSearch(page, `source=${source} | stats count`);
	await expect(rows(page).locator("td")).toHaveText(["121"]);
	await openSearch(page, `source=${source} | stats dc(src_ip)`);
	await expect(status(page)).toHaveText(/^이벤트 121건/);
	await expect(rows(page).locator("td")).toHaveText(["4"]);
	await openSearch(page, `source=${source} | stats dc(src_ip) by host | sort dc desc`);
	await expect(rows(page).first().locator("td")).toHaveText(["(값 없음)", "3"]);
});

test("OR가 있는 검색에서 값과 묶음을 눌러도 조건이 식 전체에 걸린다", async ({ page }) => {
	// 뒤쪽만 묶이면 앞쪽의 40건이 함께 나온다.
	const either = `source=${source} src_ip=198.51.100.0 OR source=${source} "E2E special"`;
	await openSearch(page, either);
	await expect(status(page)).toHaveText(/^이벤트 41건/);
	await page.locator("#search-facets").getByRole("button", { name: "4 높음" }).click();
	await expect(page.getByLabel("검색식")).toHaveValue(`(${either}) severity=4`);
	await expect(status(page)).toHaveText(/^이벤트 1건/);

	await openSearch(page, `${either} | stats count by src_ip`);
	await expect(status(page)).toHaveText(/^이벤트 41건 · 그룹 2개/);
	await page.locator("#search-table").getByRole("button", { name: "192.0.2.10" }).click();
	await expect(page.getByLabel("검색식")).toHaveValue(`(${either}) src_ip=192.0.2.10`);
	await expect(status(page)).toHaveText(/^이벤트 1건/);

	await openSearch(page, `source=${source} NOT (src_ip=198.51.100.0 OR special)`);
	await expect(status(page)).toHaveText(/^이벤트 80건/);
	await search(page, `source=${source} (special OR`);
	await expect(page.locator("#search-error")).toContainText("OR needs a condition on both sides");
	await expect(page.locator("#search-error mark")).toHaveText("O");
});

test("검색식 입력란이 고정된 머리글 뒤에 걸쳐 있으면 focus가 올 때 꺼낸다", async ({ page }) => {
	// 글을 쓰는 칸은 focus가 와도 브라우저가 윗변을 맞추지 않는다. 검색식이 여러 줄이면 같은 줄의 버튼보다 위로 길어 머리글에 걸린다.
	// 한 줄이면 브라우저가 스스로 맞춘다. 같은 조건을 되풀이해 여러 줄로 만들고(결과는 같다), 문서를 내려 입력란을 머리글에 20px 걸쳐 둔다.
	await page.setViewportSize({ width: 800, height: 600 });
	await openSearch(page, Array(8).fill(`source=${source}`).join(" "));
	expect(await page.locator("#search-q").evaluate((el) => el.clientHeight / parseFloat(getComputedStyle(el).lineHeight)), "검색식이 여러 줄이어야 이 검사에 뜻이 있다").toBeGreaterThan(2);
	const place = () => page.evaluate(() => [document.querySelector("#search-q").getBoundingClientRect().top, document.querySelector(".app-header").getBoundingClientRect().bottom]);
	const [top, bottom] = await place();
	await page.evaluate((y) => scrollTo(0, y), top - bottom + 20);
	expect((await place())[0], "입력란이 머리글에 걸려 있어야 이 검사에 뜻이 있다").toBeLessThan(bottom);
	// 마우스로 누르는 것은 옮기지 않는다. 누르는 도중에 문서가 움직이면 떼는 자리가 다른 줄이 되어 끌어 고르기와 두 번 누르기가 어긋난다.
	// 걸치지 않았을 때와 같은 자리를 눌러 같은 글이 골라지는지 견준다.
	const q = page.locator("#search-q");
	const picked = () => q.evaluate((el) => [el.selectionStart, el.selectionEnd]);
	const at = async (dx, line) => { const box = await q.boundingBox(); return [box.x + dx, box.y + box.height - 8 - line * 20]; }; // 아래에서 line번째 줄
	// 검색식이 길면 입력란 안에도 스크롤이 생기고 누르면 그것이 움직인다. 누를 때마다 안쪽을 맨 위에 두어 늘 같은 글을 누른다.
	// 고른 글도 푼다. 남아 있으면 이어지는 끌기가 그 글을 잡아 옮기는 일이 드물게 난다(브라우저의 동작).
	const outside = async () => {
		await page.locator("#search-range").focus(); // 입력란 밖에서 시작한다.
		await q.evaluate((el) => { el.scrollTop = 0; el.setSelectionRange(0, 0); });
	};
	const gestures = async () => {
		const out = [];
		await outside();
		await page.mouse.dblclick(...await at(60, 1));
		out.push(await picked());
		await outside();
		const [x, y] = await at(40, 0);
		await page.mouse.move(x, y);
		await page.mouse.down();
		await page.mouse.move(x + 200, y, { steps: 5 });
		await page.mouse.up();
		out.push(await picked());
		return out;
	};
	await page.evaluate(() => scrollTo(0, 0));
	const free = await gestures();
	expect(free[0][1] - free[0][0], "두 번 누르면 낱말이 골라진다").toBeGreaterThan(0);
	expect(free[1][1] - free[1][0], "끌면 글이 골라진다").toBeGreaterThan(5);
	await page.evaluate((y) => scrollTo(0, y), top - bottom + 20);
	const y = await page.evaluate(() => scrollY);
	expect(await gestures(), "걸쳐 있어도 같은 글이 골라진다").toEqual(free);
	expect(await page.evaluate(() => scrollY), "누르는 것으로는 문서가 움직이지 않는다").toBe(y);

	await page.locator("#search-range").focus();
	await page.keyboard.press("Shift+Tab");
	await expect(q).toBeFocused();
	expect((await place())[0]).toBeGreaterThanOrEqual(bottom);
});

test("상태 문구가 길어 머리글이 여러 줄이 돼도 고정된 머리글이 focus를 가리지 않는다", async ({ page }) => {
	await page.setViewportSize({ width: 800, height: 600 });
	await openSearch(page, `source=${source}`);
	await expect(page.locator("#ingest-status")).toHaveText(/^정상/);
	// 읽던 값이 있을 때 연결이 끊기면 "갱신 못 함 · …"이 붙어 머리글이 길어진다.
	await page.route(/\/api\/v1\/(dashboard\/summary|health)/, (route) => route.abort());
	await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
	await expect(page.locator("#ingest-status")).toHaveText(/^갱신 못 함/);
	await expect(page.locator("#health-status")).toHaveText("API 응답 없음");
	const header = () => page.evaluate(() => document.querySelector(".app-header").getBoundingClientRect().bottom);
	expect(await header(), "머리글이 두 줄보다 길어야 이 검사에 뜻이 있다").toBeGreaterThan(72);

	// 화면보다 긴 목록의 끝에서 거슬러 올라간다.
	await page.evaluate(() => {
		scrollTo(0, document.documentElement.scrollHeight);
		Array.from(document.querySelectorAll("#app-root button:not(:disabled)")).at(-1).focus();
	});
	expect(await page.evaluate(() => scrollY > 0 && document.querySelector(".app-header").getBoundingClientRect().top), "머리글이 고정돼 있다").toBe(0);
	let moved = 0;
	for (; moved < 400; moved++) {
		await page.keyboard.press("Shift+Tab");
		const [top, what] = await page.evaluate(() => {
			const el = document.activeElement;
			return [el.closest("#app-root") && el.getBoundingClientRect().top, `${el.tagName}#${el.id}.${el.className} "${el.textContent.slice(0, 20)}" scrollY=${scrollY}`];
		});
		if (top === null) break;
		expect(top, "고정된 머리글이 focus를 가리지 않는다: " + what).toBeGreaterThanOrEqual(await header());
	}
	expect(moved).toBeGreaterThan(100);
});

test("표로 focus가 들어올 때 윗변이 고정된 머리글 뒤에 있으면 꺼낸다", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 500 });
	await openSearch(page, `source=${source}`);
	// 첫 줄은 머리글 아래에 보이고 표의 윗변은 머리글 뒤에 있게 한다. 표는 화면보다 길어 브라우저가 스크롤하지 않는다.
	await page.locator("#search-table .time").first().focus();
	const edge = () => page.evaluate(() => document.querySelector("#search-table").getBoundingClientRect().top - document.querySelector(".app-header").getBoundingClientRect().bottom);
	await page.evaluate((over) => scrollBy(0, over + 10), await edge());
	expect(await edge()).toBeLessThan(0);
	await page.keyboard.press("Shift+Tab");
	await expect(page.locator("#search-table")).toBeFocused();
	expect(await edge()).toBeGreaterThanOrEqual(0);
});

test("message는 한 줄이라 줄 높이가 같고 문서는 가로로 밀리지 않는다", async ({ page }) => {
	for (const viewport of [{ width: 1280, height: 800 }, { width: 375, height: 812 }]) {
		await page.setViewportSize(viewport);
		await openSearch(page, `source=${source}`);
		const heights = await rows(page).evaluateAll((all) => all.slice(0, -1).map((row) => Math.round(row.getBoundingClientRect().height)));
		expect(new Set(heights).size, `줄 높이 ${[...new Set(heights)]}`).toBe(1);
		expect(heights[0]).toBeLessThan(32);
		expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
		// 좁은 폭에서는 막대 위의 글에 두 줄의 자리를 늘 잡는다. 고를 때 글이 한 줄 ↔ 두 줄이 되어도 막대가 움직이지 않는다.
		if (viewport.width <= 720) expect(await page.locator(".histogram-readout").evaluate((el) => el.clientHeight / parseFloat(getComputedStyle(el).lineHeight))).toBeGreaterThanOrEqual(2);
	}
});

test("키보드만으로 검색, 상세, 히스토그램, 페이지 이동을 한다", async ({ page }) => {
	const tabTo = async (locator) => {
		for (let i = 0; i < 200; i++) {
			await page.keyboard.press("Tab");
			if (!await locator.evaluate((el) => el === document.activeElement)) continue;
			expect(await page.evaluate(() => {
				const el = document.activeElement;
				return !el.closest("#app-root") || !!el.closest("dialog") ||
					el.getBoundingClientRect().top >= document.querySelector(".app-header").getBoundingClientRect().bottom;
			}), "고정된 머리글이 focus를 가리지 않는다").toBe(true);
			return;
		}
		throw new Error("Tab으로 닿지 않음: " + locator);
	};
	await openSearch(page, "severity=1 severity=2");
	await tabTo(page.getByLabel("검색식"));
	expect(await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle)).toBe("solid");
	await page.keyboard.press("Control+A");
	await page.keyboard.type(`source=${source}`);
	await page.keyboard.press("Enter");
	await expect(status(page)).toHaveText(/^이벤트 121건/);

	await tabTo(page.getByRole("slider"));
	await page.keyboard.press("End");
	await expect(page.locator(".histogram-readout")).toHaveText(/ ~ .+ · 0건( · 부분 구간(\(.+\))?)?$/); // 끝 막대는 기간의 끝에서 잘린 것일 수 있다.

	const first = rows(page).first().locator(".time");
	await tabTo(first);
	await page.keyboard.press("Enter");
	const drawer = page.getByRole("dialog");
	await expect(drawer.locator("pre")).toBeVisible();
	expect(await drawer.evaluate((el) => el.contains(document.activeElement))).toBe(true);
	await page.keyboard.press("Escape");
	await expect(drawer).toBeHidden();
	await expect(first).toBeFocused();

	await tabTo(pagerButton(page, "다음"));
	await page.keyboard.press("Enter");
	await expect(status(page)).toHaveText(/중 101~121번째/);
	await expect(status(page)).toBeFocused();
});

// 검색을 열고, 건수가 있는 막대를 돌려준다. index는 막대의 순서다.
async function openBars(page, params) {
	const answered = page.waitForResponse((res) => res.url().endsWith("/search"));
	await openSearch(page, `source=${source}`, params);
	const { buckets } = (await (await answered).json()).histogram;
	const filled = buckets.map((bucket, index) => ({ ...bucket, index })).filter((bucket) => bucket.count > 0);
	expect(filled.reduce((sum, bucket) => sum + bucket.count, 0)).toBe(121);
	return filled;
}

async function pickBar(page, bucket) {
	await page.getByRole("slider").focus();
	await page.keyboard.press("Home");
	for (let i = 0; i < bucket.index; i++) await page.keyboard.press("ArrowRight");
	await expect(page.locator(".histogram-readout")).toHaveText(new RegExp(` · ${bucket.count}건( · 부분 구간(\\(.+\\))?)?$`));
	await page.keyboard.press("Enter");
	// 경계의 이벤트가 빠지거나 두 번 세이면 건수가 막대와 달라진다.
	await expect(status(page)).toHaveText(new RegExp(`^이벤트 ${bucket.count}건`));
	await expect(status(page)).toBeFocused();
	await expect(page.getByLabel("기간")).toHaveValue("custom");
	await expect(page.getByLabel("검색식")).toHaveValue(`source=${source}`);
}

test("막대에서 고른 구간의 건수는 그 막대의 건수와 같고, 이전 기간으로 돌아온다", async ({ page }) => {
	const back = page.getByRole("button", { name: "이전 기간으로" });
	// 기간의 양 끝이 구간의 경계와 어긋나고, 끝은 이벤트가 있는 구간을 자른다.
	for (const range of [
		{ from: new Date(at.getTime() - 3600 * 1000 + 500).toISOString(), to: new Date(at.getTime() + 61 * 1000).toISOString() },
		{ from: new Date(at.getTime() - 7 * 3600 * 1000 - 1).toISOString(), to: new Date(at.getTime() + 1001).toISOString() },
		{ from: at.toISOString(), to: new Date(at.getTime() + 2 * 24 * 3600 * 1000).toISOString() },
	]) {
		for (const bucket of await openBars(page, range)) {
			await expect(back).toHaveCount(0);
			await pickBar(page, bucket);
			await back.click();
			await expect(status(page)).toHaveText(/^이벤트 121건/);
		}
	}
});

test("좁힌 뒤에 새로고침하거나 뒤로·앞으로 가도 돌아갈 곳이 맞고, 주소를 직접 열면 돌아가기가 없다", async ({ page }) => {
	const back = page.getByRole("button", { name: "이전 기간으로" });
	const [bucket] = await openBars(page, { range: "4h" });
	await pickBar(page, bucket);
	const narrowed = new RegExp(`^이벤트 ${bucket.count}건`);
	await page.reload();
	await expect(status(page)).toHaveText(narrowed);
	await back.click();
	await expect(status(page)).toHaveText(/^이벤트 121건/);
	await expect(page.getByLabel("기간")).toHaveValue("4h"); // "최근 4시간"으로 돌아온다.
	await expect(back).toHaveCount(0);
	await page.goForward();
	await expect(status(page)).toHaveText(narrowed);
	await expect(back).toBeVisible();
	await page.goBack();
	await expect(status(page)).toHaveText(/^이벤트 121건/);
	await page.goForward();
	await expect(status(page)).toHaveText(narrowed);

	const url = page.url();
	await page.goto("about:blank");
	await page.goto(url);
	await expect(status(page)).toHaveText(narrowed);
	await expect(back).toHaveCount(0);
});

test("결과 요약 줄에서 페이지를 넘기면 스크롤과 focus가 그 자리에 있다", async ({ page }) => {
	await openSearch(page, `source=${source}`);
	const next = page.locator("#search-pager").getByRole("button", { name: "다음" });
	await next.click();
	await expect(status(page)).toHaveText(/중 101~121번째/);
	await expect(next).toBeDisabled();
	expect(await page.evaluate(() => scrollY)).toBe(0);
	const previous = page.locator("#search-pager").getByRole("button", { name: "이전" });
	await previous.click();
	await expect(status(page)).toHaveText(/중 1~100번째/);
	await expect(status(page)).toBeFocused(); // 누른 "이전"은 첫 페이지에서 꺼진다.
});

test("응답이 온 뒤의 같은 자리를 두 번 누른 둘째 누름으로 다시 눌러도 한 페이지만 넘어간다", async ({ page }) => {
	await openSearch(page, `source=${source}`);
	await page.getByLabel("페이지 크기").selectOption("50");
	await expect(status(page)).toHaveText(/중 1~50번째/);
	for (const pager of [page.locator("#search-pager"), page.locator(".search-list .pager")]) {
		const next = pager.getByRole("button", { name: "다음" });
		await next.scrollIntoViewIfNeeded();
		const box = await next.boundingBox();
		const at = [box.x + box.width / 2, box.y + box.height / 2];
		await page.mouse.click(...at);
		await expect(status(page)).toHaveText(/중 51~100번째/);
		// 새로 그린 버튼이 같은 자리에 있으면 둘째 누름이 거기에 닿는다. 아래쪽은 focus가 위로 가며 자리가 달라질 수 있다.
		// mouse.click의 clickCount는 누름을 그 수만큼 보낸다. 둘째 누름만 보낸다.
		await page.mouse.down({ clickCount: 2 });
		await page.mouse.up({ clickCount: 2 });
		await page.waitForTimeout(500);
		await expect(status(page)).toHaveText(/중 51~100번째/);
		await page.locator("#search-pager").getByRole("button", { name: "이전" }).press("Enter");
		await expect(status(page)).toHaveText(/중 1~50번째/);
	}
});

test("위에서 넘기고 응답을 기다리는 동안 친 글자와 스크롤한 자리가 그대로다", async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 400 });
	await openSearch(page, `source=${source}`);
	let sent = 0;
	await page.route("**/api/v1/events/search", async (route) => {
		sent++;
		await new Promise((resolve) => setTimeout(resolve, 700));
		await route.continue();
	});
	const next = page.locator("#search-pager").getByRole("button", { name: "다음" });
	const query = page.getByLabel("검색식");

	// 늦은 응답이 focus를 버튼으로 가져가면 친 글자가 사라지고 공백과 Enter가 "다음"을 누른다.
	await next.click();
	await query.click();
	await page.keyboard.press("End");
	await page.keyboard.type(" severity>=1 x", { delay: 60 }); // 응답이 오는 때를 넘겨서 친다.
	await expect(status(page)).toHaveText(/중 101~121번째/);
	await expect(query).toHaveValue(`source=${source} severity>=1 x`);
	await expect(query).toBeFocused();
	expect(sent).toBe(1);

	// 기다리며 스크롤한 자리도 그대로다. focus는 넘긴 버튼이나 결과 요약으로 가되 문서를 끌어올리지 않는다.
	await query.fill(`source=${source}`);
	const previous = page.locator("#search-pager").getByRole("button", { name: "이전" });
	await previous.click();
	await page.evaluate(() => scrollTo(0, 300));
	await expect(status(page)).toHaveText(/중 1~100번째/);
	await expect(next).toBeEnabled();
	expect(await page.evaluate(() => scrollY)).toBe(300);
	await next.focus();
	await next.press("Enter");
	await page.evaluate(() => scrollTo(0, 300));
	await expect(status(page)).toHaveText(/중 101~121번째/);
	await expect(status(page)).toBeFocused(); // 누른 "다음"은 끝 페이지에서 꺼져 결과 요약으로 간다.
	expect(await page.evaluate(() => scrollY)).toBe(300);
	expect(sent).toBe(3);
});

// 붙은 열 이름과 머리글, focus가 있는 요소의 자리
const sticky = (page) => page.evaluate(() => {
	const wrap = document.querySelector("#search-table"), th = wrap.querySelector("th").getBoundingClientRect();
	const active = document.activeElement.getBoundingClientRect(), facets = document.querySelector("#search-facets");
	const over = document.elementFromPoint(th.left + 20, th.top + 10);
	return {
		fits: wrap.classList.contains("fits"), header: document.querySelector(".app-header").getBoundingClientRect().bottom, thTop: th.top, thBottom: th.bottom,
		over: over && (over.closest("th") ? "th" : over.closest(".app-header") ? "header" : "other"), activeTop: active.top, inRows: !!document.activeElement.closest("#search-table tbody"),
		facetsTop: facets.getBoundingClientRect().top, facetsBottom: facets.getBoundingClientRect().bottom, facetsScroll: facets.scrollHeight - facets.clientHeight,
		side: document.documentElement.scrollWidth - document.documentElement.clientWidth,
	};
});

test("표가 자리에 다 들어오면 열 이름이 머리글 아래에 붙고, 넘치면 붙지 않고 표만 가로로 스크롤한다", async ({ page }) => {
	await page.setViewportSize({ width: 1600, height: 600 });
	await openSearch(page, `source=${source}`);
	await expect(page.locator("#search-table.fits")).toHaveCount(1);
	await page.evaluate(() => scrollTo(0, 1200));
	let at = await sticky(page);
	expect(Math.abs(at.thTop - at.header)).toBeLessThan(1); // 머리글 바로 아래다.
	expect(at.over).toBe("th"); // 줄이 열 이름 위에 그려지지 않는다.
	expect(Math.abs(at.facetsTop - at.header - 8)).toBeLessThan(1); // 분포도 옆에 붙는다.
	expect(at.facetsBottom).toBeLessThanOrEqual(600);

	// 열을 모두 고르면 표가 넘친다. 붙이면 문서가 가로로 밀리므로 붙이지 않는다.
	await page.evaluate(() => { for (const box of document.querySelectorAll("#search-columns input:not(:checked)")) box.click(); });
	await expect(page.locator("#search-table.fits")).toHaveCount(0);
	await page.evaluate(() => scrollTo(0, 1200));
	at = await sticky(page);
	expect(at.thBottom).toBeLessThan(at.header);
	expect(at.side).toBe(0);
	expect(await page.locator("#search-table").evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);

	// 열을 줄이면 다시 붙는다. 창을 좁혀 넘치면 다시 풀린다.
	await page.evaluate(() => { Array.from(document.querySelectorAll("#search-columns input:checked")).slice(2).forEach((box) => box.click()); });
	await expect(page.locator("#search-table.fits")).toHaveCount(1);
	at = await sticky(page);
	expect(Math.abs(at.thTop - at.header)).toBeLessThan(1);
	await page.evaluate(() => { for (const box of document.querySelectorAll("#search-columns input:not(:checked)")) box.click(); });
	await page.evaluate(() => { Array.from(document.querySelectorAll("#search-columns input:checked")).slice(6).forEach((box) => box.click()); });
	await page.setViewportSize({ width: 800, height: 600 });
	await expect(page.locator("#search-table.fits")).toHaveCount(0);
	expect((await sticky(page)).side).toBe(0);
	await page.setViewportSize({ width: 1600, height: 600 });
	await expect(page.locator("#search-table.fits")).toHaveCount(1);

	// 720px 이하에서는 머리글이 붙지 않으므로 표가 들어와도 붙이지 않는다.
	await page.evaluate(() => { Array.from(document.querySelectorAll("#search-columns input:checked")).forEach((box) => box.click()); });
	await page.setViewportSize({ width: 720, height: 600 });
	await expect(page.locator("#search-table.fits")).toHaveCount(0);
	expect(await page.locator("#search-table").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true); // 넘쳐서가 아니다.
	await page.setViewportSize({ width: 721, height: 600 });
	await expect(page.locator("#search-table.fits")).toHaveCount(1);
});

test("알림은 붙은 열 이름의 위에 있어 닫을 수 있고, 분포는 낮은 창에서 안에서 스크롤한다", async ({ page }) => {
	await page.setViewportSize({ width: 1600, height: 400 });
	await openSearch(page, `source=${source}`);
	await expect(page.locator("#search-table.fits")).toHaveCount(1);
	// 오른쪽 아래에 뜨는 알림의 닫기가 열 이름의 줄 위에 오게 문서를 맞춘다.
	const gap = await page.evaluate(() => {
		MiniSIEM.report($("<p>").text("알림 시험 ".repeat(8)));
		const head = document.querySelector("#search-table thead").getBoundingClientRect(), button = document.querySelector("#app-reports button").getBoundingClientRect();
		return Math.round(head.top - button.top + 4);
	});
	// 열 이름이 아래에 있으면 문서를 올리고, 위에 있으면 창을 낮춰 알림을 올린다.
	if (gap >= 0) await page.evaluate((y) => scrollBy(0, y), gap);
	else await page.setViewportSize({ width: 1600, height: 400 + gap });
	const close = page.locator("#app-reports button");
	expect(await close.evaluate((button) => {
		const at = button.getBoundingClientRect();
		const under = document.elementsFromPoint(at.left + at.width / 2, at.top + at.height / 2);
		return { overTh: under.some((el) => el.matches("#search-table th")), hit: under[0] === button };
	})).toEqual({ overTh: true, hit: true });
	await close.click({ timeout: 3000 });
	await expect(close).toHaveCount(0);

	// 분포가 창보다 길면 붙은 채로 안에서 끝까지 본다.
	await page.setViewportSize({ width: 1600, height: 240 });
	await page.evaluate(() => scrollTo(0, 900));
	const facets = await page.locator("#search-facets").evaluate((el) => {
		el.scrollTop = el.scrollHeight;
		const box = el.getBoundingClientRect(), last = el.querySelector("section:last-of-type li:last-child").getBoundingClientRect();
		return { top: box.top - document.querySelector(".app-header").getBoundingClientRect().bottom, bottom: box.bottom, scrolls: el.scrollHeight > el.clientHeight, lastBottom: last.bottom, window: innerHeight };
	});
	expect(facets.scrolls).toBe(true);
	expect(Math.abs(facets.top - 8)).toBeLessThan(1);
	expect(facets.bottom).toBeLessThanOrEqual(facets.window);
	expect(facets.lastBottom).toBeLessThanOrEqual(facets.bottom); // 마지막 값까지 보인다.
	expect(await page.locator("#search-facets > summary").evaluate((el) => getComputedStyle(el).outlineOffset)).toBe("-2px"); // 스크롤 상자가 테두리를 자르지 않게 안쪽에 그린다.
});

test("키보드로 줄을 오르내려도 focus가 붙은 열 이름과 머리글에 가리지 않는다", async ({ page }) => {
	await page.setViewportSize({ width: 1600, height: 500 });
	await openSearch(page, `source=${source}`);
	await expect(page.locator("#search-table.fits")).toHaveCount(1);
	await rows(page).first().locator(".time").focus();
	for (const key of [...Array(45).fill("Tab"), ...Array(40).fill("Shift+Tab")]) {
		await page.keyboard.press(key);
		const at = await sticky(page);
		if (at.inRows) expect(at.activeTop, key).toBeGreaterThanOrEqual(at.thBottom - 0.5);
	}
	expect((await sticky(page)).inRows).toBe(true);

	// 옆 상세의 앞뒤 이벤트로 옮겨도 연 줄이 열 이름 밑으로 들어가지 않는다.
	await page.evaluate(() => scrollTo(0, 900));
	await rows(page).nth(30).locator(".time").click();
	await expect(page.locator("#event-drawer")).toBeVisible();
	const opened = () => page.evaluate(() => {
		const row = document.querySelector("#search-table tr:has([aria-current])").getBoundingClientRect();
		return row.top - document.querySelector("#search-table th").getBoundingClientRect().bottom;
	});
	for (let i = 0; i < 25; i++) {
		await page.locator("#event-prev").click();
		expect(await opened(), "앞 이벤트 " + i).toBeGreaterThanOrEqual(-0.5);
	}
});

// RFC 4180을 읽는다. 모든 칸이 따옴표 안에 있다.
function parseCSV(text) {
	const rows = [[]];
	for (const [, value, end] of text.matchAll(/"((?:[^"]|"")*)"(,|\r\n)/g)) {
		rows.at(-1).push(value.replaceAll('""', '"'));
		if (end !== ",") rows.push([]);
	}
	return rows.slice(0, -1);
}

for (const [name, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 812 } })) {
	test(`받은 파일은 API의 결과와 같다 (${name})`, async ({ page, request }) => {
		await page.setViewportSize(viewport);
		// 수식이 될 값과 여러 줄인 값
		const formula = event({ message: `\t=HYPERLINK("http://example.invalid","가,나")\r\n끝`, username: "-1", host: "+x" });
		const only = "export-" + randomUUID();
		const lines = [formula, event({ message: "plain", attributes: { n: "BIG" } })].map((ev) => JSON.stringify({ ...ev, source: only }).replace('"BIG"', BIG));
		const sent = await request.post("/api/v1/events/bulk", { headers: { "Content-Type": "application/x-ndjson", Authorization: "Bearer " + process.env.MINISIEM_INGEST_TOKEN }, data: lines.join("\n") });
		expect(await sent.json()).toMatchObject({ accepted: 2, rejected: 0 });
		const query = `source=${source} OR source=${only}`;
		await openSearch(page, query);
		await expect(status(page)).toHaveText(/^이벤트 123건/);
		await expectNoSideScroll(page);

		// 페이지를 작게 만들어 커서로 잇게 한다.
		const pages = [];
		await page.route("**/events/search", (route) => {
			const body = route.request().postDataJSON();
			pages.push(body);
			return route.continue({ postData: JSON.stringify({ ...body, page_size: 50 }) });
		});
		const save = async (kind) => {
			const waiting = page.waitForEvent("download");
			await page.getByRole("button", { name: kind + " 받기" }).press("Enter");
			const download = await waiting;
			await expect(page.locator("#export-result")).toHaveText("이벤트 123건을 모두 저장했습니다.");
			await expect(page.locator("#export-result")).toBeFocused();
			await expectNoSideScroll(page);
			expect(download.suggestedFilename()).toMatch(new RegExp(`^minisiem-\\d{8}T\\d{6}-\\d{8}T\\d{6}\\.${kind.toLowerCase()}$`));
			return readFile(await download.path(), "utf8");
		};
		const json = await save("JSON");
		expect(pages).toHaveLength(3);
		const { from, to } = pages[0];
		const response = await (await request.post("/api/v1/events/search", { data: { query, from, to, page_size: 1000 } })).text();
		// 원문까지 같아야 큰 수가 바뀌지 않은 것이다.
		expect(json.replaceAll(/,\n(?=\{)/g, ",")).toBe(response.slice(response.indexOf("["), response.indexOf(',"total":')) + "\n");
		expect(json).toContain(`"n":${BIG}`);

		const csv = await save("CSV");
		expect(csv.startsWith("\ufeff")).toBe(true);
		const [header, ...rows] = parseCSV(csv.slice(1));
		const { items } = JSON.parse(response);
		expect(rows).toHaveLength(items.length);
		for (const [i, item] of items.entries()) {
			const got = Object.fromEntries(header.map((field, j) => [field, rows[i][j]]));
			for (const field of header) {
				let want = item[field] ?? "";
				if (field === "tags" && want) want = JSON.stringify(want);
				if (field === "attributes") {
					expect(JSON.parse(got[field])).toEqual(want);
					continue;
				}
				// 수식이 될 값에만 작은따옴표가 붙는다.
				if (item.source === only && item.username && ["message", "username", "host"].includes(field)) want = "'" + want;
				expect(got[field], field).toBe(String(want));
			}
		}
		expect(csv).toContain(`{""n"":${BIG}}`);
	});
}

test("직접 지정한 기간은 다음 페이지와 새로고침에서 그대로다", async ({ page }) => {
	const sent = [];
	page.on("request", (req) => { if (req.url().endsWith("/search")) sent.push(req.postDataJSON()); });
	const range = { from: new Date(at.getTime() - 1500).toISOString(), to: new Date(at.getTime() + 1).toISOString() };
	await page.goto("/#/search?" + new URLSearchParams({ q: `source=${source}`, ...range }));
	await expect(status(page)).toHaveText(/^이벤트 120건/); // 1초 뒤의 이벤트는 빠진다.
	await expect(page.getByLabel("기간")).toHaveValue("custom");
	await pagerButton(page, "다음").click();
	await expect(status(page)).toHaveText(/중 101~120번째/);
	await page.getByRole("button", { name: "검색", exact: true }).click();
	await expect(status(page)).toHaveText(/중 1~100번째/);
	expect(sent).toHaveLength(3);
	for (const body of sent) expect(body).toMatchObject(range);
});

test("주소의 기간이 길거나 잘못돼도 페이지가 가로로 밀리지 않는다", async ({ page }) => {
	await page.setViewportSize({ width: 375, height: 812 });
	await page.goto("/#/search?" + new URLSearchParams({ from: "x".repeat(300), to: at.toISOString() }));
	await expect(page.getByRole("alert")).toContainText("요청을 처리할 수 없음");
	await expect(page.locator("#time-range")).toHaveText(/^x{300} ~ [^(]+ \(UTC[+-]\d\d:\d\d\)$/);
	await expectNoSideScroll(page);
});

test.describe("서머타임이 끝나는 기간", () => {
	test.use({ timezoneId: "America/New_York" });

	test("시작과 끝의 UTC 차이를 모두 표시한다", async ({ page }) => {
		await openSearch(page, "", { from: "2026-10-31T12:00:00Z", to: "2026-11-02T12:00:00Z" });
		await expect(page.locator("#time-range")).toHaveText("2026-10-31 08:00:00 ~ 2026-11-02 07:00:00 (시작 UTC-04:00, 끝 UTC-05:00)");
	});
});

test("검색식 오류는 위치를 보여 주고, 연결이 끊기면 다시 시도할 수 있다", async ({ page }) => {
	await openSearch(page, `source=${source}`);
	await search(page, `source=${source} 한글=x`);
	const error = page.getByRole("alert");
	await expect(error).toContainText(`${source.length + 9}번째 글자`);
	await expect(error.locator("mark")).toHaveText("한");
	await expect(rows(page)).toHaveCount(0);

	await page.route("**/events/search", (route) => route.abort());
	await search(page, `source=${source}`);
	await expect(error).toContainText("연결 끊김");
	await page.unroute("**/events/search");
	await error.getByRole("button", { name: "다시 시도" }).click();
	await expect(status(page)).toHaveText(/^이벤트 121건/);
	await expect(error).toBeEmpty();
});

for (const [name, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 812 } })) {
	test(`검색을 저장하고, 다시 열고, 지운다 (${name})`, async ({ page, request }) => {
		await page.setViewportSize(viewport);
		const title = `e2e ${randomUUID()} ${HTML}${"n".repeat(60)}`; // 끊을 곳이 없는 긴 이름
		const query = `source=${source} | stats count by src_ip | sort count desc | limit 2`;
		const panel = page.locator("#search-saved");
		const link = panel.getByRole("link", { name: title });
		const unfold = () => panel.locator("summary").press("Enter");
		try {
			await openSearch(page, query, { range: "4h" });
			await unfold();
			await panel.getByLabel("이름").fill(title);
			await page.keyboard.press("Enter");
			await expect(page.locator("#saved-status")).toHaveText(`'${title}' 검색을 저장했습니다.`);
			await expect(panel.locator("li").filter({ hasText: title })).toContainText("최근 4시간 · " + query);
			await expectNoSideScroll(page);

			// 같은 이름은 덮어쓰지 않고, 틀린 식은 자리를 알린다.
			await panel.getByLabel("이름").fill(title);
			await page.keyboard.press("Enter");
			await expect(page.locator("#saved-error")).toContainText("같은 이름의 저장된 검색이 있습니다");
			await page.getByLabel("검색식").fill("host=(");
			await panel.getByRole("button", { name: "모두가 보는 목록에 저장" }).click();
			await expect(page.locator("#saved-error mark")).toHaveText("(");
			await expectNoSideScroll(page);

			// 새로 연 화면에서 골라 실행한다. 새로고침과 뒤로 가기가 그대로 된다.
			await openSearch(page, `source=${source}`);
			await page.reload();
			await unfold();
			await link.click();
			await expect(status(page)).toHaveText(/^이벤트 121건 · 그룹 2개/);
			await expect(panel).not.toHaveAttribute("open");
			await page.reload();
			await expect(status(page)).toHaveText(/^이벤트 121건 · 그룹 2개/);
			await expect(page.getByLabel("검색식")).toHaveValue(query);
			await expect(page.getByLabel("기간")).toHaveValue("4h");
			await page.goBack();
			await expect(page.getByLabel("검색식")).toHaveValue(`source=${source}`);
			await expect(status(page)).toHaveText(/^이벤트 121건 중/);

			await unfold();
			const remove = panel.getByRole("button", { name: `'${title}' 삭제` });
			await remove.press("Enter");
			const dialog = page.getByRole("dialog");
			await expect(dialog).toContainText(title);
			await expect(dialog.getByRole("button", { name: "취소" })).toBeFocused();
			await expectNoSideScroll(page);
			expect(await dialog.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
			await page.keyboard.press("Escape");
			await expect(remove).toBeFocused();
			await remove.press("Enter");
			await dialog.getByRole("button", { name: "삭제" }).click();
			await expect(page.locator("#saved-status")).toHaveText(`'${title}' 검색을 삭제했습니다.`);
			await expect(page.locator("#saved-status")).toBeFocused();
			await expect(link).toHaveCount(0);
		} finally {
			const { items } = await (await request.get("/api/v1/saved-searches")).json();
			for (const item of items.filter((item) => item.name === title)) await request.delete("/api/v1/saved-searches/" + item.id);
		}
	});
}

test.describe("옆 상세", () => {
	const IPV6 = "2001:0db8:85a3:08d3:1319:8a2e:0370:7348";
	const drawer = (page) => page.locator("#event-drawer");
	const isModal = (page) => drawer(page).evaluate((el) => el.matches(":modal"));
	const time = (page, i) => rows(page).nth(i).locator(".time");
	const columns = (page) => page.locator("#search-table th").evaluateAll((all) => all.filter((el) => el.offsetParent).map((el) => el.textContent.split(" ")[0]));
	const open = async (page, i) => {
		await time(page, i).click();
		await expect(drawer(page).locator("pre")).toBeVisible();
	};

	// 스크롤할 수 있는 범위 안에서만 맞는다. 맨 위나 맨 아래에 닿았으면 맞출 수 없으니, 닿지 않은 것부터 확인한다.
	async function expectSamePlace(page, locator, y) {
		const edge = await page.evaluate(() => scrollY === 0 || scrollY + innerHeight >= document.documentElement.scrollHeight - 1);
		expect(edge, "스크롤이 맨 위나 맨 아래에 닿아 있으면 이 검사에 뜻이 없다").toBe(false);
		const now = (await locator.boundingBox()).y;
		expect(Math.abs(now - y), `y가 ${y}에서 ${now}로 움직였다`).toBeLessThan(2);
	}

	test("1280px에서는 결과 옆에 열고 표에 견줄 열만 남긴다", async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 800 });
		await openSearch(page, `source=${source}`);
		const all = await columns(page);
		expect(all.length).toBeGreaterThan(3);
		await page.locator("#search-facets > summary").click(); // 접어 둔 분포는 닫은 뒤에도 접혀 있다.
		await open(page, 5);
		expect(await isModal(page)).toBe(false);
		expect(await columns(page)).toEqual(["timestamp", "severity", "src_ip", "message"]);
		await expect(page.locator("#search-facets")).toBeHidden();
		await expect(page.locator("#search-narrow-note")).toHaveText("상세를 연 동안에는 표에 시각, 심각도, src_ip, message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다.", { useInnerText: true });
		const fits = () => page.locator("#search-table").evaluate((el) => el.scrollWidth <= el.clientWidth);
		expect(await fits(), "표가 가로로 넘치지 않는다").toBe(true);
		// 1366px부터는 host도 남는다.
		await page.setViewportSize({ width: 1366, height: 800 });
		expect(await columns(page)).toEqual(["timestamp", "severity", "host", "src_ip", "message"]);
		await expect(page.locator("#search-narrow-note")).toHaveText("상세를 연 동안에는 표에 시각, 심각도, src_ip, host, message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다.", { useInnerText: true });
		expect(await fits(), "표가 가로로 넘치지 않는다").toBe(true);
		expect((await rows(page).first().locator(".cell-message").boundingBox()).width).toBeGreaterThanOrEqual(160);
		await expectNoSideScroll(page);
		await page.setViewportSize({ width: 1365, height: 800 });
		expect(await columns(page)).toEqual(["timestamp", "severity", "src_ip", "message"]);
		await page.setViewportSize({ width: 1280, height: 800 });
		// 열 선택에서 끈 열은 남기지 않는다.
		const toggle = () => page.evaluate(() => document.querySelector('#search-columns input[value="src_ip"]').click());
		await toggle();
		expect(await columns(page)).toEqual(["timestamp", "severity", "message"]);
		await expect(page.locator("#search-narrow-note")).toHaveText("상세를 연 동안에는 표에 시각, 심각도, message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다.", { useInnerText: true }); // 안내도 바로 따른다.
		await page.setViewportSize({ width: 1366, height: 800 });
		await expect(page.locator("#search-narrow-note")).toHaveText("상세를 연 동안에는 표에 시각, 심각도, host, message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다.", { useInnerText: true });
		await page.setViewportSize({ width: 1280, height: 800 });
		await toggle();
		expect(await columns(page)).toEqual(["timestamp", "severity", "src_ip", "message"]);
		await expect(time(page, 5)).toHaveAttribute("aria-current", "true");
		await expect(page.locator("#search-table [aria-current]")).toHaveCount(1);
		await expect(page.locator("#event-position")).toHaveText("6 / 100");
		expect((await drawer(page).boundingBox()).width).toBe(400);
		await expectNoSideScroll(page);

		await drawer(page).getByRole("button", { name: "상세 닫기" }).click();
		await expect(drawer(page)).toBeHidden();
		expect(await columns(page)).toEqual(all);
		await expect(page.locator("#search-facets")).toBeVisible();
		expect(await page.locator("#search-facets").evaluate((el) => el.open)).toBe(false);
		await expect(page.locator("#search-table [aria-current]")).toHaveCount(0);
	});

	test("1600px에서는 분포만 숨기고, 1920px에서는 그대로이고, 1279px에서는 모달이다", async ({ page }) => {
		await page.setViewportSize({ width: 1600, height: 900 });
		// 보통 값의 이벤트만 본다. action과 username이 긴 special 이벤트(severity 4)가 있으면 열 여덟이 1600px에 들어가지 않는다.
		await openSearch(page, `source=${source} severity=2`);
		const all = await columns(page);
		await open(page, 2);
		expect(await isModal(page)).toBe(false);
		expect(await columns(page)).toEqual(all);
		await expect(page.locator("#search-facets")).toBeHidden();
		await expect(page.locator("#search-narrow-note")).toBeHidden();
		await expect(page.locator("#search-wide-note")).toBeVisible();
		expect((await drawer(page).boundingBox()).width).toBe(440);
		expect((await rows(page).first().locator(".cell-message").boundingBox()).width).toBeGreaterThanOrEqual(160);
		expect(await page.locator("#search-table").evaluate((el) => el.scrollWidth <= el.clientWidth), "표가 가로로 넘치지 않는다").toBe(true);
		await expectNoSideScroll(page);

		await page.setViewportSize({ width: 1920, height: 1080 });
		expect(await columns(page)).toEqual(all);
		await expect(page.locator("#search-facets")).toBeVisible();
		await expect(page.locator("#search-narrow-note")).toBeHidden();
		await expect(page.locator("#search-wide-note")).toBeHidden();
		expect((await drawer(page).boundingBox()).width).toBe(440);
		await expectNoSideScroll(page);
		await page.keyboard.press("Escape"); // 마우스로 열어 focus가 표에 있다.
		await expect(drawer(page)).toBeHidden();
		await expect(page.locator("#search-facets")).toBeVisible();

		await page.setViewportSize({ width: 1279, height: 800 });
		await open(page, 2);
		expect(await isModal(page)).toBe(true);
		expect(await columns(page)).toEqual(all);
		await expect(page.locator("#search-narrow-note")).toBeHidden();
		await expect(drawer(page).getByRole("button", { name: "앞 이벤트" })).toBeVisible();
		await expect(drawer(page).getByRole("button", { name: "다음 이벤트" })).toBeVisible();
		await expectNoSideScroll(page);
	});

	for (const width of [1280, 1279]) {
		test(`${width}px: Enter로 열면 닫기에, Esc로 닫으면 보던 줄에 focus가 있다`, async ({ page }) => {
			await page.setViewportSize({ width, height: 800 });
			await openSearch(page, `source=${source}`);
			await time(page, 3).focus();
			await page.keyboard.press("Enter");
			await expect(drawer(page).getByRole("button", { name: "상세 닫기" })).toBeFocused();
			await page.keyboard.press("Escape");
			await expect(drawer(page)).toBeHidden();
			await expect(time(page, 3)).toBeFocused();

			// 앞뒤 버튼으로 옮겼으면 옮겨 간 줄이다.
			await page.keyboard.press("Enter");
			const next = drawer(page).getByRole("button", { name: "다음 이벤트" });
			await next.focus();
			await page.keyboard.press("Enter");
			await expect(page.locator("#event-position")).toHaveText("5 / 100");
			await expect(next).toBeFocused();
			await expect(time(page, 4)).toHaveAttribute("aria-current", "true");
			await page.keyboard.press("Escape");
			await expect(drawer(page)).toBeHidden();
			await expect(time(page, 4)).toBeFocused();
			await expect(drawer(page).locator("#event-body > *")).toHaveCount(0);
		});
	}

	for (const width of [1280, 1600]) {
	test(`${width}px: 열거나 닫거나 줄을 바꿔도 누른 줄이 화면의 같은 자리에 있다`, async ({ page }) => {
		// 위의 세 줄을 IPv6로 바꿔 두 줄로 만든다. 1280px에서는 열이 줄면 한 줄이 되어 아래 줄이 올라온다.
		// 1280px에서 src_ip는 상세를 열어도 남으므로, 그때 숨는 dst_ip에 넣는다.
		const field = width === 1280 ? "dst_ip" : "src_ip";
		await page.route("**/api/v1/events/search", async (route) => {
			const response = await route.fetch();
			const body = await response.json();
			for (const item of body.items.slice(0, 3)) item[field] = IPV6;
			await route.fulfill({ response, json: body });
		});
		await page.setViewportSize({ width, height: 600 });
		await openSearch(page, `source=${source}`);
		if (field === "dst_ip") await page.evaluate(() => document.querySelector('#search-columns input[value="dst_ip"]').click());
		const height = async (i) => (await rows(page).nth(i).boundingBox()).height;
		const tall = await height(0);
		expect(tall, "IPv6가 든 줄은 두 줄이어야 이 검사에 뜻이 있다").toBeGreaterThan(await height(5) + 10);

		await page.evaluate(() => scrollTo(0, 400));
		const row = rows(page).nth(10);
		let y = (await row.boundingBox()).y;
		await open(page, 10);
		if (width === 1280) expect(await height(0)).toBeLessThan(tall - 10);
		await expectSamePlace(page, row, y);

		const other = rows(page).nth(14);
		y = (await other.boundingBox()).y;
		await time(page, 14).click();
		await expect(page.locator("#event-position")).toHaveText("15 / 100");
		await expectSamePlace(page, other, y);

		await drawer(page).getByRole("button", { name: "상세 닫기" }).click();
		await expect(drawer(page)).toBeHidden();
		expect(await height(0)).toBeCloseTo(tall, 0);
		await expectSamePlace(page, other, y);
	});
	}

	test("폭이 1280px을 넘나들어도 같은 이벤트, 스크롤, focus가 남고 다시 읽지 않는다", async ({ page }) => {
		let reads = 0;
		page.on("request", (request) => { if (/\/api\/v1\/events\/[0-9a-f-]{36}/.test(request.url())) reads++; });
		await page.setViewportSize({ width: 1280, height: 400 });
		await openSearch(page, `source=${source}`);
		await time(page, 0).focus(); // 창이 낮아 상세가 옆에서도 모달에서도 80px 넘게 스크롤된다.
		await page.keyboard.press("Enter");
		await expect(drawer(page).locator("pre")).toContainText(`"big": ${BIG}`);
		const value = drawer(page).locator("dl button.value").nth(3);
		await value.focus();
		expect(await drawer(page).evaluate((el) => {
			el.scrollTop = 80;
			return el.scrollTop;
		})).toBe(80);
		// 폭에 따라 안내 줄이 생기거나 없어지므로 scrollTop이 아니라 보이는 자리를 견준다.
		const place = () => page.evaluate(() => document.querySelector("#event-body > dl").getBoundingClientRect().top - document.querySelector("#event-drawer").getBoundingClientRect().top);
		const placed = await place();

		for (const [width, modal] of [[1279, true], [1280, false], [1279, true]]) {
			await page.setViewportSize({ width, height: 400 });
			await expect.poll(() => isModal(page)).toBe(modal);
			await expect(drawer(page).locator("pre")).toContainText(`"big": ${BIG}`);
			await expect(value).toBeFocused();
			await expect(page.locator("#event-position")).toHaveText("1 / 100");
			await expect(time(page, 0)).toHaveAttribute("aria-current", "true");
			expect(Math.abs(await place() - placed), "상세 안의 스크롤 위치").toBeLessThan(2);
		}
		expect(reads).toBe(1);

		// 표에 있던 focus는 모달이 될 때 닫기로 옮긴다. 모달 밖에 남을 수 없다.
		await page.setViewportSize({ width: 1280, height: 400 });
		await expect.poll(() => isModal(page)).toBe(false);
		await time(page, 1).focus();
		await page.setViewportSize({ width: 1279, height: 400 });
		await expect(drawer(page).getByRole("button", { name: "상세 닫기" })).toBeFocused();
		expect(reads).toBe(1);

		// 다른 이벤트로 옮기면 맨 위에서 시작한다. 낮은 창에서는 짧은 이벤트의 상세도 스크롤된다.
		await page.setViewportSize({ width: 1280, height: 300 });
		await expect.poll(() => isModal(page)).toBe(false);
		for (const [name, position] of [["다음 이벤트", "2 / 100"], ["앞 이벤트", "1 / 100"]]) {
			expect(await drawer(page).evaluate((el) => {
				el.scrollTop = 60;
				return el.scrollTop;
			})).toBe(60);
			await drawer(page).getByRole("button", { name }).click();
			await expect(page.locator("#event-position")).toHaveText(position);
			await expect(drawer(page).locator("pre")).toBeAttached();
			expect(await drawer(page).evaluate((el) => el.scrollHeight > el.clientHeight + 60), "스크롤할 수 있어야 이 검사에 뜻이 있다").toBe(true);
			expect(await drawer(page).evaluate((el) => el.scrollTop)).toBe(0);
		}
	});

	test("맨 위에 있던 모달 상세를 넓혀도 맨 위에 있고, 폭에 맞는 안내 줄이 생긴다", async ({ page }) => {
		await page.setViewportSize({ width: 1279, height: 400 });
		await openSearch(page, `source=${source}`);
		await open(page, 0);
		expect(await isModal(page)).toBe(true);
		for (const [width, note] of [[1280, "#search-narrow-note"], [1279, null], [1600, "#search-wide-note"]]) {
			await page.setViewportSize({ width, height: 400 });
			await expect.poll(() => isModal(page)).toBe(!note);
			expect(await drawer(page).evaluate((el) => [el.scrollTop, el.scrollHeight > el.clientHeight])).toEqual([0, true]);
			await expect(drawer(page).locator(".event-head")).toBeInViewport({ ratio: 1 });
			if (note) await expect(page.locator(note)).toBeVisible(); // 안내는 맨 위의 값과 message 아래로 옮겼다.
		}
	});

	test("읽는 중에 폭이 경계를 넘어도 본문이 채워진다", async ({ page }) => {
		let release;
		const held = new Promise((resolve) => { release = resolve; });
		await page.route(/\/api\/v1\/events\/[0-9a-f-]{36}/, async (route) => {
			await held;
			await route.continue();
		});
		await page.setViewportSize({ width: 1280, height: 800 });
		await openSearch(page, `source=${source}`);
		await time(page, 0).click();
		await expect(drawer(page).getByRole("status").filter({ hasText: "불러오는 중" })).toBeVisible();
		await page.setViewportSize({ width: 1279, height: 800 });
		await expect.poll(() => isModal(page)).toBe(true);
		await page.setViewportSize({ width: 1280, height: 800 });
		await expect.poll(() => isModal(page)).toBe(false);
		release();
		await expect(drawer(page).locator("pre")).toContainText(`"big": ${BIG}`);
	});

	test("머리글이 길어져도 옆 상세가 그 뒤에 가리지 않는다", async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 800 });
		await openSearch(page, `source=${source}`);
		await expect(page.locator("#ingest-status")).toHaveText(/^정상/);
		const header = () => page.evaluate(() => document.querySelector(".app-header").getBoundingClientRect().bottom);
		const short = await header();
		await page.route(/\/api\/v1\/(dashboard\/summary|health)/, (route) => route.abort());
		await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
		await expect(page.locator("#ingest-status")).toHaveText(/^갱신 못 함/);
		await expect(page.locator("#health-status")).toHaveText("API 응답 없음");
		expect(await header(), "머리글이 길어져야 이 검사에 뜻이 있다").toBeGreaterThan(short + 10);

		await open(page, 0);
		await page.evaluate(() => scrollTo(0, 500));
		const tall = await page.evaluate(() => document.querySelector(".app-header").offsetHeight);
		expect(await page.evaluate(() => document.documentElement.style.getPropertyValue("--header"))).toBe(tall + "px");
		expect(await page.evaluate(() => getComputedStyle(document.documentElement).scrollPaddingTop)).toBe(tall + 8 + "px");
		expect(Math.abs((await drawer(page).boundingBox()).y - tall - 8)).toBeLessThan(1);
		expect((await drawer(page).getByRole("button", { name: "상세 닫기" }).boundingBox()).y).toBeGreaterThan(await header());
	});

	// 나중에 연 모달이 맨 위에 놓인다. 상세를 모달로 다시 열면 로그인 창을 덮어 로그인하지 않은 사람에게 앞의 이벤트가 보인다.
	test("로그인 창이 떠 있을 때 폭이 1280px을 넘으면 상세를 다시 열지 않고 닫는다", async ({ page, context }) => {
		const login = page.getByRole("dialog", { name: "MiniSIEM 로그인" });
		for (const [from, to] of [[1280, 1279], [1279, 1280]]) {
			await page.setViewportSize({ width: from, height: 800 });
			await openSearch(page, `source=${source}`);
			await open(page, 0);
			// 만료를 상세가 아닌 요청이 알린다. 상세에는 앞 이벤트의 값이 그대로 있다.
			await context.clearCookies();
			await page.evaluate(() => { MiniSIEM.api.request("GET", "/me").catch(() => {}); });
			await expect(login).toBeVisible();
			await expect(drawer(page).locator("pre")).toContainText(`"big": ${BIG}`);

			await page.setViewportSize({ width: to, height: 800 });
			await expect(drawer(page)).toBeHidden();
			await expect(drawer(page).locator("#event-body > *")).toHaveCount(0);
			expect(await drawer(page).evaluate((el, text) => el.innerHTML.includes(text), BIG)).toBe(false);
			expect(await page.evaluate(() => {
				const box = document.querySelector("#login-password").getBoundingClientRect();
				return [!!document.activeElement.closest("#login-dialog"), !!document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2).closest("#login-dialog")];
			}), "focus와 맨 위가 로그인 창이다").toEqual([true, true]);

			await login.getByLabel("비밀번호").fill(process.env.MINISIEM_PASSWORD);
			await login.getByLabel("비밀번호").press("Enter");
			await expect(login).toBeHidden();
			await expect(status(page)).toHaveText(/^이벤트 121건/);
			await expect(drawer(page)).toBeHidden();
		}
	});

	test("삭제 확인 창이 떠 있을 때 폭이 1280px 아래로 줄면 상세를 닫는다", async ({ page, request }) => {
		const title = "e2e side " + randomUUID();
		const panel = page.locator("#search-saved");
		const confirm = page.locator("#saved-delete-dialog");
		try {
			await page.setViewportSize({ width: 1280, height: 800 });
			await openSearch(page, `source=${source}`);
			await panel.locator("summary").click();
			await panel.getByLabel("이름").fill(title);
			await page.keyboard.press("Enter");
			await expect(page.locator("#saved-status")).toHaveText(`'${title}' 검색을 저장했습니다.`);
			await open(page, 0);
			await panel.getByRole("button", { name: `'${title}' 삭제` }).click();
			await expect(confirm).toBeVisible();

			await page.setViewportSize({ width: 1279, height: 800 });
			await expect(drawer(page)).toBeHidden();
			await expect(drawer(page).locator("#event-body > *")).toHaveCount(0);
			expect(await page.evaluate(() => !!document.activeElement.closest("#saved-delete-dialog"))).toBe(true);
			await confirm.getByRole("button", { name: "삭제" }).click();
			await expect(page.locator("#saved-status")).toHaveText(`'${title}' 검색을 삭제했습니다.`);
		} finally {
			const { items } = await (await request.get("/api/v1/saved-searches")).json();
			for (const item of items.filter((item) => item.name === title)) await request.delete("/api/v1/saved-searches/" + item.id);
		}
	});

	test("세션이 끝나면 로그인 창이 옆 상세를 덮고, 다른 사용자에게 앞의 이벤트가 남지 않는다", async ({ page, context }) => {
		const login = page.getByRole("dialog", { name: "MiniSIEM 로그인" });
		const expire = async () => {
			await page.setViewportSize({ width: 1280, height: 800 });
			await openSearch(page, `source=${source}`);
			await open(page, 0);
			await context.clearCookies();
			await drawer(page).getByRole("button", { name: "다음 이벤트" }).click();
			await expect(login).toBeVisible();
			// 옆 상세는 모달이 아니다. 로그인 창이 모달이라 그 위를 덮어 누를 수 없다.
			expect(await page.evaluate(() => {
				const box = document.querySelector("#event-close").getBoundingClientRect();
				return !!document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2).closest("#event-drawer");
			})).toBe(false);
		};
		const enter = async (name) => {
			await login.getByLabel("아이디").fill(name);
			await login.getByLabel("비밀번호").fill(process.env.MINISIEM_PASSWORD);
			await login.getByLabel("비밀번호").press("Enter");
		};

		// 같은 사용자가 다시 들어오면 검색을 새로 하고 상세는 닫혀 있다.
		await expire();
		await enter(process.env.MINISIEM_USER);
		await expect(login).toBeHidden();
		await expect(status(page)).toHaveText(/^이벤트 121건/);
		await expect(drawer(page)).toBeHidden();
		await expect(drawer(page).locator("#event-body > *")).toHaveCount(0);

		await expire();
		await context.route("**/api/v1/login", (route) => route.fulfill({ json: { username: "next-user" } }));
		await context.route("**/api/v1/me", (route) => route.fulfill({ json: { username: "next-user" } }));
		await context.route("**/api/v1/dashboard/summary?*", (route) => route.fulfill({ status: 503, json: { code: "search_failed", message: "m", details: null, request_id: "r" } }));
		await enter("next-user");
		await expect(page.locator("#user-name")).toHaveText("next-user");
		await expect(page).toHaveURL(/#\/overview$/);
		expect(await page.evaluate((text) => document.documentElement.innerHTML.includes(text), source)).toBe(false);
		expect(await page.evaluate(() => document.documentElement.innerHTML.includes("e2e special"))).toBe(false);
	});
});
