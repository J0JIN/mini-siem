const { randomUUID } = require("node:crypto");
const { test, expect } = require("@playwright/test");

// 요약은 DB 전체를 센다. 다른 파일의 테스트가 동시에 이벤트를 넣으면 건수가 달라지므로 playwright.config.js가 하나씩 실행한다.
// 기본 탐지 규칙(severity 5, 로그인 실패, 악성코드 차단)에 걸리는 값은 쓰지 않는다.
const run = randomUUID();
const source = "e2e-" + run;
const HTML = `<img src=x onerror="window.xss=1">`;

function events(count, fields) {
	const timestamp = new Date(Date.now() - 2 * 60 * 1000).toISOString();
	return Array.from({ length: count }, () => ({ timestamp, source_type: source, source, severity: 2, message: "e2e overview", ...fields }));
}

async function send(request, list) {
	const res = await request.post("/api/v1/events/bulk", {
		headers: { "Content-Type": "application/x-ndjson", Authorization: "Bearer " + process.env.MINISIEM_INGEST_TOKEN }, data: list.map((e) => JSON.stringify(e)).join("\n"),
	});
	expect(await res.json()).toMatchObject({ accepted: list.length, rejected: 0 });
}

// 규칙을 직접 실행해 Alert를 하나 만들고 규칙은 지운다. Alert를 지우는 API는 없어 CI가 DB에서 지운다.
async function raiseAlert(request, name, ip) {
	const created = await request.post("/api/v1/rules", { data: {
		name, description: "", enabled: false, query: `source=${source} src_ip=${ip}`, window_seconds: 600, threshold: 5,
		group_by: "src_ip", severity: 4, cooldown_seconds: 600, schedule_seconds: 60,
	} });
	expect(created.status()).toBe(201);
	const { id } = await created.json();
	const ran = await request.post(`/api/v1/rules/${id}/run`);
	expect((await ran.json()).detections).toHaveLength(1);
	expect((await request.delete(`/api/v1/rules/${id}`)).status()).toBe(204);
}

let problems;
test.beforeEach(async ({ page }) => {
	problems = [];
	page.on("pageerror", (err) => problems.push(String(err)));
	await page.clock.install(); // 시간은 그대로 흐르고, 필요할 때 앞으로 넘긴다.
});
test.afterEach(async ({ page }) => {
	expect(problems).toEqual([]);
	expect(await page.evaluate(() => window.xss)).toBeUndefined();
});

const status = (page) => page.locator("#overview-status");
const total = (page) => page.locator("#overview-events .figures a", { hasText: "구간 전체" });
const recent = (page) => page.locator("#overview-events .figures a", { hasText: "최근 15분" });
const open = (page) => page.locator("#overview-alerts .figures a", { hasText: "열린 Alert" });
const number = async (locator) => Number((await locator.innerText()).match(/([\d,]+)건/)[1].replaceAll(",", ""));
const text = (n) => n.toLocaleString("ko-KR") + "건";

async function openOverview(page, query = "") {
	await page.goto("/#/overview" + query);
	await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
}

// 갱신 주기 하나를 넘기고 새로 읽은 이벤트 요약을 돌려준다.
async function nextRefresh(page) {
	const summary = page.waitForResponse("**/dashboard/summary?*");
	await page.clock.fastForward(30_000);
	return (await (await summary).json()).events;
}

// 위에 줄이 늘어도 제자리에 있다. 페이지가 짧아 더 내릴 수 없으면 맞출 수 없다.
// 스크롤이 0인데 줄이 위로 움직인 것도 맞출 수 없다. 더 올릴 곳이 없다.
async function expectSamePlace(page, locator, y) {
	const { top, bottom } = await page.evaluate(() => ({ top: scrollY === 0, bottom: scrollY + innerHeight >= document.documentElement.scrollHeight - 1 }));
	const now = (await locator.boundingBox()).y;
	if (!bottom && !(top && now < y)) expect(Math.abs(now - y), `y가 ${y}에서 ${now}로 움직였다`).toBeLessThan(2);
}

async function expectNoSideScroll(page) {
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
}

// 같은 DB에 여러 번 실행해도 상위 10개에 들 만큼의 건수다.
async function enoughForTop(request) {
	const to = new Date(Math.ceil(Date.now() / 60_000) * 60_000);
	const params = new URLSearchParams({ from: new Date(to - 24 * 3600 * 1000).toISOString(), to: to.toISOString() });
	const { events: { src_ip, username } } = await (await request.get("/api/v1/dashboard/summary?" + params)).json();
	return Math.max(20, ...[src_ip, username].map((list) => (list[9]?.count ?? 0) + 1));
}

for (const [name, viewport] of [
	["desktop", { width: 1280, height: 800 }],
	["mobile", { width: 375, height: 812 }],
	["wide", { width: 1920, height: 1080 }],
]) {
	const ip = "2001:db8:" + randomUUID().slice(0, 4).replace(/^0*(?=.)/, "") + "::1"; // 실행마다 다르다.
	test.describe(name, () => {
		test.use({ viewport });

		test("이벤트와 Alert가 들어오면 화면과 상단이 스스로 갱신된다", async ({ page, request }) => {
			const count = await enoughForTop(request);
			await send(request, events(count, { src_ip: ip, username: `kim ${name} ${run} ${HTML}` }));
			await page.goto("/");
			await expect(page.locator("#app-nav a[aria-current]")).toHaveText("Overview");
			await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
			await expect(page.locator("#ingest-status")).toHaveText(/^정상 · 마지막 \d+초 전 \(기준 5분\)$/);
			await expect(page.locator("#health-status")).toHaveText("정상");
			await expect(page.locator("#time-range")).toHaveText(/^\d{4}-.+ ~ \d{4}-.+ \(UTC[+-]\d\d:\d\d\)$/);
			const opened = await number(open(page));
			const ipRow = page.locator("[data-field=src_ip] li", { hasText: ip });
			await expect(ipRow.locator(".number")).toHaveText(count.toLocaleString("ko-KR"));
			await expect(page.locator("[data-field=username]")).toContainText(`kim ${name} ${run} ${HTML}`);

			const alert = `e2e ${name} ${run} ${HTML}`;
			await send(request, events(7, { src_ip: ip, severity: 3 }));
			await raiseAlert(request, alert, ip);
			// 읽던 곳은 갱신해도 그대로다.
			const link = ipRow.getByRole("link");
			await link.focus();
			await page.evaluate(() => { window.focused = document.activeElement; });
			const { y } = await link.boundingBox();
			const after = await nextRefresh(page);
			// 전에 있던 이벤트는 그사이 구간을 벗어날 수 있어, 전체는 응답과 비교하고 늘어난 수는 이 테스트의 IP로 확인한다.
			await expect(total(page)).toContainText(text(after.total));
			await expect(recent(page)).toContainText(text(after.last_15m));
			await expect(open(page)).toContainText(text(opened + 1));
			await expect(page.locator("#open-alerts")).toHaveText(`열린 Alert ${text(opened + 1)}`);
			await expect(ipRow.locator(".number")).toHaveText((count + 7).toLocaleString("ko-KR"));
			expect(await page.evaluate(() => document.activeElement === window.focused)).toBe(true);
			await expectSamePlace(page, link, y);
			// focus 없이 스크롤만 해도 같다.
			await link.blur();
			const heading = page.getByRole("heading", { name: "source_type" });
			await heading.evaluate((el) => el.scrollIntoView());
			const place = await heading.boundingBox();
			await raiseAlert(request, alert + " 2", ip);
			await nextRefresh(page);
			await expect(open(page)).toContainText(text(opened + 2));
			await expectSamePlace(page, heading, place.y);
			await expect(page.locator("#app-root img")).toHaveCount(0);
			await expectNoSideScroll(page);
			if (name === "desktop") {
				// 수치의 심각도 이름은 목록의 심각도와 같은 색이고, 옅은 이름의 밑줄도 본문 글자색을 기준으로 한다.
				const style = (selector, property) => page.locator(selector).first().evaluate((el, property) => getComputedStyle(el)[property], property);
				expect(await style("#overview-alerts .figures .severity-4", "color")).toBe(await style(".recent-alerts .severity-4", "color"));
				expect(await style("#overview-alerts .figures .severity-4", "color")).not.toBe(await style("#overview-alerts .figures .severity-1", "color"));
				expect(await style("#overview-alerts .figures a > span", "textDecorationColor")).toBe(await style(".recent-alerts a", "textDecorationColor"));
				// 4는 채운 표시다. 누를 수 있는 표시에만 밑줄이 있고, 그 밑줄은 본문색이 아니라 표시의 글자색 그대로다(채운 바탕 위에서 보여야 한다).
				expect(await style(".recent-alerts .severity-4", "backgroundColor")).not.toBe("rgba(0, 0, 0, 0)");
				expect(await style(".recent-alerts .severity-4", "textDecorationLine")).toBe("none");
				for (const mark of ["#overview-alerts .figures .severity-5", "#overview-alerts .figures .severity-4", "[data-field=severity] .severity"]) {
					expect(await style(mark, "textDecorationLine"), mark).toBe("underline");
					expect(await style(mark, "textDecorationColor"), mark).toBe(await style(mark, "color"));
				}
				await page.locator("#overview-alerts .figures a", { has: page.locator(".severity-5") }).hover();
				expect(await style("#overview-alerts .figures .severity-5", "textDecorationColor")).toBe(await style("#overview-alerts .figures .severity-5", "color"));
			}
			// 1600px 이상이면 Alert와 이벤트가 나란히 놓인다. 큰 수치는 열린 Alert 하나다.
			const [left, right] = await Promise.all(["#overview-alerts", "#overview-events"].map((id) => page.locator(id).boundingBox()));
			expect(right.x >= left.x + left.width).toBe(viewport.width >= 1600);
			expect(await page.locator(".figures b").evaluateAll((all) => all.filter((b) => getComputedStyle(b).fontSize === "28px").map((b) => b.parentElement.innerText))).toEqual([expect.stringMatching(/^열린 Alert\s/)]);

			// 막대로 읽은 건수의 합이 전체와 같다.
			const bars = page.getByRole("slider");
			const buckets = await page.locator(".histogram-bars > div").count();
			await bars.focus();
			let sum = 0;
			for (let i = 0; i < buckets; i++) {
				sum += await number(page.locator(".histogram-readout"));
				await page.keyboard.press("ArrowRight");
			}
			expect(sum).toBe(await number(total(page)));
			// 마지막 막대는 조회 범위의 끝에서 잘린다. 글의 구간이 머리글의 조회 범위를 넘지 않는다.
			await page.keyboard.press("End");
			const until = (text) => text.match(/~ (\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)/)[1];
			expect(until(await page.locator(".histogram-readout").innerText()) <= until(await page.locator("#time-range").innerText())).toBe(true);
			const ticks = await page.locator(".histogram-ticks span").count();
			expect(ticks >= 3 && ticks <= 8).toBe(true);

			// 최근 Alert는 상세 주소로 간다.
			await page.locator(".recent-alerts a", { hasText: `e2e ${name} ${run}` }).first().click();
			await expect(page).toHaveURL(/#\/alerts\?id=[0-9a-f-]{36}$/);
			await expect(page.locator("#open-alerts")).toHaveText(`열린 Alert ${text(opened + 2)}`);
		});
	});
}

test("누른 값마다 Search의 건수가 같다", async ({ page, request }) => {
	test.slow(); // 값마다 검색 화면을 다녀온다.
	await send(request, [
		...events(3, { src_ip: "2001:db8::21", username: `a "b" \\ | c ${run}`, severity: 4 }),
		...events(2, { timestamp: new Date(Date.now() - 5 * 3600 * 1000).toISOString(), username: `호스트 ${run}` }),
	]);
	await openOverview(page);
	const links = page.locator("#overview-events a");
	const count = await links.count();
	expect(count).toBeGreaterThan(10);
	for (let i = 0; i < count; i++) {
		const link = links.nth(i);
		const label = await link.innerText();
		const row = page.locator("#overview-events li", { has: page.locator("a") }).nth(i);
		const want = (await row.locator("b, .number").innerText()).replace("건", "");
		await link.click();
		await expect(page.locator("#search-status"), label).toHaveText(new RegExp(`^이벤트 ${want}건`));
		await page.goBack();
		await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
	}

	// 건수가 있는 막대를 마우스와 키보드로 연다.
	const slots = page.locator(".histogram-bars > div");
	// 건수가 있는 막대는 열 때마다 다시 찾는다. Search에 다녀오면 Overview를 새로 읽는데, 그사이 구간의 경계(매시 0분, 30분)를 넘으면
	// 막대가 한 칸씩 밀려 앞에서 찾아 둔 자리가 빈 막대가 된다.
	for (const how of ["mouse", "keyboard"]) {
		const filled = await slots.evaluateAll((all) => all.map((el, i) => (el.firstChild.offsetHeight ? i : -1)).filter((i) => i >= 0));
		expect(filled.length).toBeGreaterThan(1);
		const i = how === "mouse" ? filled[0] : filled.at(-1);
		if (how === "mouse") {
			await slots.nth(i).hover();
		} else {
			await page.getByRole("slider").focus();
			await page.keyboard.press("Home");
			for (let k = 0; k < i; k++) await page.keyboard.press("ArrowRight");
		}
		const want = await number(page.locator(".histogram-readout"));
		expect(want).toBeGreaterThan(0);
		if (how === "mouse") await slots.nth(i).click();
		else await page.keyboard.press("Enter");
		await expect(page.locator("#search-status")).toHaveText(new RegExp(`^이벤트 ${want.toLocaleString("ko-KR")}건`));
		await page.goBack();
		await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
	}
});

test("구간은 주소에 남고, 새로고침과 뒤로 가기에서 유지된다", async ({ page }) => {
	await openOverview(page);
	const range = page.getByLabel("구간 최근"); // 막대의 이름에도 "구간"이 있다.
	await expect(range).toHaveValue("24h");
	for (const value of ["1h", "30d"]) {
		await range.selectOption(value);
		await expect(page).toHaveURL(new RegExp(`#/overview\\?range=${value}$`));
		await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
	}
	await page.reload();
	await expect(range).toHaveValue("30d");
	await expect(status(page)).toHaveText(/기준 · 30초마다 갱신$/);
	await page.goBack();
	await expect(range).toHaveValue("1h");
});

test("연결이 끊기면 이전 값과 그 시각을 남기고, 돌아오면 이어서 갱신한다", async ({ page, request }) => {
	await send(request, events(1, {}));
	await openOverview(page);
	const before = await total(page).innerText();
	await page.route("**/dashboard/summary?*", (route) => route.abort());
	await page.clock.fastForward(30_000);
	await expect(page.locator("#overview-error")).toContainText("연결 끊김");
	await expect(page.locator("#overview-events > .note")).toContainText("의 값을 보여 줍니다");
	await expect(total(page)).toHaveText(before);
	await expect(page.locator("#ingest-status")).toHaveText(/^갱신 못 함 · .+에 정상/);
	await page.unroute("**/dashboard/summary?*");
	await page.locator("#overview-error").getByRole("button", { name: "다시 시도" }).click();
	await expect(page.locator("#overview-error")).toBeEmpty();
	await expect(page.locator("#ingest-status")).toHaveText(/^정상/);
});

test("수집이 멈추면 머리글 아래에 띠가 생기고, 메뉴가 커진 머리글을 따라 붙는다", async ({ page, request }) => {
	await send(request, events(1, {}));
	await page.setViewportSize({ width: 1000, height: 400 });
	await openOverview(page);
	await expect(page.locator("#ingest-band")).toBeHidden();
	const header = () => page.locator(".app-header").evaluate((el) => el.getBoundingClientRect().bottom);
	const before = await header();
	// 응답의 마지막 수집 시각만 12분 전으로 바꾼다.
	await page.route("**/dashboard/summary?*", async (route) => {
		const response = await route.fetch();
		const body = await response.json();
		body.events.last_ingested_at = new Date(Date.now() - 12 * 60_000).toISOString();
		await route.fulfill({ response, json: body });
	});
	await page.clock.fastForward(30_000);
	await expect(page.locator("#ingest-status")).toHaveText("멈춤");
	await expect(page.locator("#ingest-band")).toHaveText(/^수집 멈춤 마지막 이벤트가 1[12]분 전에 들어왔습니다\(기준 5분\)\. 최근 구간의 건수와 탐지 결과가 실제보다 적을 수 있습니다\.$/);
	await expect(page.locator("#ingest-change")).toHaveText("수집이 멈췄습니다.");
	await expect(page.locator("#overview-events .figures [role=img]")).toHaveAttribute("aria-label", "수집이 멈춰 실제보다 적을 수 있습니다");
	// 띠는 머리글의 둘째 줄이고 양 끝까지 간다. 내려가도 메뉴는 그 아래에 붙어 있다.
	const band = await page.locator("#ingest-band").boundingBox();
	expect([band.x, band.width]).toEqual([0, await page.evaluate(() => document.documentElement.clientWidth)]);
	await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
	expect(await page.evaluate(() => scrollY)).toBeGreaterThan(100);
	const after = await header();
	// 머리글의 높이는 문구의 줄 수에 따라 달라 전과 비교하지 않는다. 띠가 머리글의 마지막 줄인지를 본다(아래는 머리글의 선 1px).
	expect(band.height).toBeGreaterThan(25);
	expect(Math.round(after - (band.y + band.height))).toBe(1);
	await expect.poll(async () => Math.round(await page.locator("#app-nav a").first().evaluate((el) => el.getBoundingClientRect().top) - after)).toBe(8);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

	await page.unroute("**/dashboard/summary?*");
	await page.clock.fastForward(30_000);
	await expect(page.locator("#ingest-band")).toBeHidden();
	await expect(page.locator("#ingest-change")).toHaveText("수집이 다시 정상입니다.");
	await expect.poll(header).toBe(before);
});

test("브라우저의 시계가 이틀 틀려도 지금의 구간과 수집 상태를 보여 준다", async ({ page, request }) => {
	await send(request, events(1, {}));
	await openOverview(page);
	const [want, status] = [await number(total(page)), await page.locator("#ingest-status").getAttribute("class")];
	expect(want).toBeGreaterThan(0);
	for (const days of [-2, 2]) {
		await page.clock.setSystemTime(Date.now() + days * 24 * 3600 * 1000);
		await page.reload();
		await expect(total(page)).toContainText(text(want));
		await expect(page.locator("#ingest-status")).toHaveClass(status);
	}
});
