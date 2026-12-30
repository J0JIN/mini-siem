const { randomUUID } = require("node:crypto");
const { test, expect } = require("@playwright/test");

// 실제 API와 worker로 규칙에서 Alert까지 잇는다. 규칙의 이름은 "e2e "로 시작해야 CI가 그 Alert를 지운다. 규칙은 테스트가 지운다.
// 기본 탐지 규칙(severity 5, 로그인 실패, 악성코드 차단)에 걸리는 값은 쓰지 않는다.
const HTML = `<img src=x onerror="window.xss=1">`;

let source, name, problems;
test.beforeEach(async ({ page }) => {
	source = "e2e-" + randomUUID();
	name = "e2e " + source.slice(4) + " " + HTML + "n".repeat(80); // 끊을 곳이 없는 긴 이름
	problems = [];
	page.on("pageerror", (err) => problems.push(String(err)));
});
test.afterEach(async ({ page, request }) => {
	const { items } = await (await request.get("/api/v1/rules")).json();
	for (const rule of items.filter((item) => item.name.startsWith("e2e "))) await request.delete("/api/v1/rules/" + rule.id);
	expect(problems).toEqual([]);
	expect(await page.evaluate(() => window.xss)).toBeUndefined();
});

// fields는 모든 이벤트에 넣을 값이거나, 순서를 받아 그 값을 돌려주는 함수다.
async function send(request, count, fields) {
	const timestamp = new Date(Date.now() - 20 * 1000).toISOString();
	const lines = Array.from({ length: count }, (_, i) => JSON.stringify({ timestamp, source_type: "application", source, severity: 2, message: `e2e ${i} ${HTML}`, ...(typeof fields === "function" ? fields(i) : fields) }));
	const res = await request.post("/api/v1/events/bulk", { headers: { "Content-Type": "application/x-ndjson", Authorization: "Bearer " + process.env.MINISIEM_INGEST_TOKEN }, data: lines.join("\n") });
	expect(await res.json()).toMatchObject({ accepted: count, rejected: 0 });
}

function spec(fields) {
	return { name, description: "", enabled: false, query: `source=${source}`, window_seconds: 600, threshold: 5, group_by: "username",
		severity: 4, cooldown_seconds: 600, schedule_seconds: 60, ...fields };
}

async function create(request, fields) {
	const res = await request.post("/api/v1/rules", { data: spec(fields) });
	expect(res.status()).toBe(201);
	return (await res.json()).id;
}

async function expectNoSideScroll(page) {
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
	expect(await page.evaluate(() => [...document.querySelectorAll("dialog[open]")].filter((el) => el.scrollWidth > el.clientWidth).length)).toBe(0);
}

const notice = (page) => page.locator("#rules-notice");
const drawer = (page) => page.locator("#alert-drawer");
const found = (page) => page.locator("#search-status");

// 규칙을 만들어 켠 뒤 worker가 만든 Alert를 상세까지 연다. act는 요소를 누르고, 마우스와 키보드가 다르다.
async function fromRuleToAlert(page, act, fill) {
	await act(page.getByRole("link", { name: "Rules", exact: true }));
	await expect(page.locator("#rules-status")).toHaveText(/^규칙 \d+개 중 \d+개 켜짐/);
	await act(page.getByRole("button", { name: "새 규칙" }));
	await expect(page.locator("#rule-title")).toBeFocused();
	await fill(page.getByLabel("이름"), name);
	await fill(page.getByLabel("검색식"), `source=${source} |`);
	await fill(page.getByLabel("그룹 필드"), "username");
	await fill(page.getByLabel("실행 간격"), "5");
	await act(page.getByRole("button", { name: "저장" }));
	// 틀린 곳을 알려 주고 입력한 내용은 남는다.
	await expect(page.locator("#rule-query-error")).toContainText("번째 글자");
	await expect(page.getByLabel("검색식")).toBeFocused();
	await expect(page.getByLabel("이름")).toHaveValue(name);
	await expectNoSideScroll(page);
	await fill(page.getByLabel("검색식"), `source=${source}`);
	await act(page.getByRole("button", { name: "저장" }));
	await expect(notice(page)).toContainText("꺼진 상태로 저장했습니다");
	const toggle = page.getByRole("switch");
	await expect(toggle).toHaveAttribute("aria-checked", "false");

	await act(page.getByRole("button", { name: "미리보기" }));
	await expect(page.locator("#rule-check-status")).toHaveText("미리보기 결과: 임계치를 넘은 그룹 1개");
	await expect(page.locator(".detections li")).toContainText("6건");
	await expectNoSideScroll(page);
	await act(toggle);
	await expect(toggle).toHaveAttribute("aria-checked", "true");
	await expect(toggle).toBeFocused();

	// worker가 실행할 때까지 다시 조회한다.
	await act(page.locator("#rule-state").getByRole("link", { name: "이 규칙의 Alert" }));
	const row = page.locator("#alerts-list li");
	await expect(async () => {
		await act(page.getByRole("button", { name: "조회" }));
		await expect(row).toHaveCount(1, { timeout: 2000 });
	}).toPass({ timeout: 40_000 });
	await expect(row).toContainText(name);
	await expect(row).toContainText("열림");
	await expectNoSideScroll(page);
	await act(row.getByRole("link"));
	await expect(drawer(page).locator(".evidence li")).toHaveCount(6);
}

test("이벤트가 많아도 서로 다른 값이 임계치에 못 미치면 탐지하지 않고, 넘으면 Alert에 그 수가 보인다", async ({ page, request }) => {
	await send(request, 10, (i) => ({ username: "distinct", src_ip: `192.0.2.${i % 2 + 1}` }));
	await page.goto("/#/rules?id=new");
	await page.getByLabel("이름").fill(name);
	await page.getByLabel("검색식").fill(`source=${source} username=distinct`);
	await page.getByLabel("그룹 필드").fill("username");
	await page.getByLabel("서로 다른 값을 셀 필드").fill("username");
	await page.getByLabel("임계치").fill("3");
	await page.getByRole("button", { name: "저장" }).click();
	await expect(page.getByLabel("서로 다른 값을 셀 필드")).toBeFocused(); // 그룹 필드와 같다.
	await page.getByLabel("서로 다른 값을 셀 필드").fill("src_ip");
	await page.getByRole("button", { name: "저장" }).click();
	await expect(notice(page)).toContainText("꺼진 상태로 저장했습니다");
	await page.getByRole("button", { name: "미리보기" }).click();
	await expect(page.locator("#rule-check-status")).toHaveText("미리보기 결과: 임계치를 넘은 그룹이 없습니다.");

	await send(request, 1, { username: "distinct", src_ip: "192.0.2.3" });
	// 실행은 먼저 묻는다. 열리면 취소에 있고, Esc로 닫으면 누른 버튼으로 돌아오며 실행하지 않는다.
	const runButton = page.getByRole("button", { name: "지금 실행…" }), yes = page.getByRole("button", { name: "실행", exact: true });
	const ask = page.getByRole("dialog", { name: "규칙을 지금 실행할까요?" });
	let runs = 0;
	page.on("request", (sent) => { if (sent.method() === "POST" && sent.url().endsWith("/run")) runs++; });
	// 좁은 폭에서는 "실행"이 방금 누른 버튼의 자리에 뜬다. 같은 자리를 두 번 눌러도 둘째 누름이 실행하지 않는다.
	const viewport = page.viewportSize();
	await page.setViewportSize({ width: 900, height: 320 });
	await runButton.click();
	await expect(ask.getByRole("button", { name: "취소" })).toBeFocused();
	const target = await yes.boundingBox();
	await page.keyboard.press("Escape");
	await expect(ask).toBeHidden();
	await expect(runButton).toBeFocused();
	await runButton.evaluate((el, top) => scrollBy(0, el.getBoundingClientRect().top - top), target.y);
	const from = await runButton.boundingBox();
	const [left, right] = [Math.max(from.x, target.x), Math.min(from.x + from.width, target.x + target.width)];
	expect(right - left, "두 버튼이 가로로 겹친다").toBeGreaterThan(8);
	expect(Math.abs(from.y - target.y), "세로로도 겹친다").toBeLessThan(2);
	const [x, y] = [(left + right) / 2, target.y + target.height / 2];
	for (const gap of [0, 150, 400]) {
		await page.mouse.click(x, y);
		await page.waitForTimeout(gap);
		await page.mouse.click(x, y);
		await expect(ask).toBeVisible();
		await page.keyboard.press("Escape");
		await expect(ask).toBeHidden();
	}
	// 꺼져 있을 때 누르기 시작해 켜진 뒤에 떼어도 실행하지 않는다.
	await page.mouse.click(x, y);
	await page.mouse.down();
	await expect(yes).toBeEnabled();
	await page.mouse.up();
	await expect(ask).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(ask).toBeHidden();
	expect(runs).toBe(0);
	await expect(page.locator("#rule-check-status")).toHaveText("미리보기 결과: 임계치를 넘은 그룹이 없습니다.");
	// 잠깐 뒤에는 같은 자리의 "실행"이 눌린다.
	await page.mouse.click(x, y);
	await expect(yes).toBeEnabled();
	await page.mouse.click(x, y);
	await expect(ask).toBeHidden();
	await page.setViewportSize(viewport);
	await expect(page.locator(".detections li")).toContainText("서로 다른 src_ip 3개 · 이벤트 11건");
	expect(runs).toBe(1);
	await page.locator("#rule-state").getByRole("link", { name: "이 규칙의 Alert" }).click();
	await page.locator("#alerts-list li").getByRole("link").click();
	await expect(drawer(page).locator("#alert-body > dl")).toContainText("서로 다른 src_ip 3개 (임계치 3개).");
	await drawer(page).locator("#alert-related a").click();
	await expect(found(page)).toHaveText(/^이벤트 11건/);
});

for (const [device, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 812 } })) {
	test.describe(device, () => {
		test.use({ viewport });

		test("규칙을 만들고, 미리 보고, 켜고, Alert의 근거를 검색하고, 상태를 바꾼다", async ({ page, request }) => {
			test.setTimeout(90_000);
			await send(request, 6, { username: `kim "k" \\ | ${HTML}` + "z".repeat(300) });
			await send(request, 2, { username: "다른 사람" });
			await page.goto("/");
			await fromRuleToAlert(page, (locator) => locator.click(), (locator, value) => locator.fill(value));
			const detail = page.url();
			expect(detail).toMatch(/#\/alerts\?rule_id=[0-9a-f-]{36}&id=[0-9a-f-]{36}$/);
			await expectNoSideScroll(page);

			// 근거 하나, 그리고 관련 이벤트 전체
			// 근거의 줄을 누르면 주소는 그대로이고 그 자리에서 펼친다. 이벤트 하나로 가는 링크는 펼친 곳에 있다.
			await drawer(page).locator(".evidence summary").first().click();
			expect(page.url()).toBe(detail);
			await drawer(page).locator(".evidence-open a").first().click();
			await expect(found(page)).toHaveText(/^이벤트 1건/);
			await page.goBack();
			await drawer(page).locator("#alert-related a").click();
			await expect(found(page)).toHaveText(/^이벤트 6건/);
			await page.goBack();

			// 건수는 worker가 언제든 바꾸므로, 상태를 바꾼 뒤 상단이 새로 읽은 값을 보여 주는지만 본다.
			let opened;
			page.on("response", async (res) => {
				if (res.request().method() === "PATCH") opened = undefined;
				if (!res.url().includes("/dashboard/summary")) return;
				const body = await res.json().catch(() => null); // 취소한 요청은 본문이 없다.
				if (body) opened = body.alerts.open;
			});
			await drawer(page).getByRole("button", { name: "조사 중으로 변경" }).click();
			await expect(page.locator("#alert-state b")).toHaveText("조사 중");
			await expect(page.locator("#alert-notice")).toBeFocused();
			await expect(async () => {
				expect(opened).toBeDefined();
				expect(await page.locator("#open-alerts").innerText()).toBe(`열린 Alert ${opened.toLocaleString("ko-KR")}건`);
			}).toPass({ timeout: 10_000 });
			await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();
			await expect(drawer(page)).toBeHidden();
			await expect(page.locator("#alerts-list li")).toContainText("조사 중");

			// 규칙을 지워도 Alert는 남고, 그룹만으로 근거를 찾는다.
			await page.goto(detail);
			await drawer(page).getByRole("link", { name: "규칙 보기" }).click();
			await page.getByRole("button", { name: "규칙 삭제" }).click();
			await expectNoSideScroll(page);
			await page.getByRole("dialog").getByRole("button", { name: "삭제" }).click();
			await expect(notice(page)).toContainText("규칙을 삭제했습니다");
			await expect(page.locator("#rules-list")).not.toContainText(name);
			await page.goto(detail);
			await expect(drawer(page)).toContainText("지워진 규칙");
			await drawer(page).locator("#alert-related a").click();
			await expect(found(page)).toHaveText(/^이벤트 [\d,]+건/);
			await page.goBack();
			await expect(page.locator("#app-root img")).toHaveCount(0);
		});
	});
}

test("키보드만으로 규칙을 만들고 켜고, Alert를 열어 상태를 바꾸고, 규칙을 지운다", async ({ page, request }) => {
	test.setTimeout(90_000);
	const tabTo = async (locator) => {
		await expect(locator).toBeVisible();
		for (let i = 0; i < 200; i++) {
			if (await locator.evaluate((el) => el === document.activeElement)) break;
			await page.keyboard.press("Tab");
		}
		await expect(locator).toBeFocused();
		expect(await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle)).toBe("solid");
		expect(await page.evaluate(() => {
			const el = document.activeElement;
			return !el.closest("#app-root") || !!el.closest("dialog") ||
				el.getBoundingClientRect().top >= document.querySelector(".app-header").getBoundingClientRect().bottom;
		}), "고정된 머리글이 focus를 가리지 않는다").toBe(true);
	};
	const act = async (locator) => { await tabTo(locator); await page.keyboard.press("Enter"); };
	const fill = async (locator, value) => { await tabTo(locator); await page.keyboard.press("Control+A"); await page.keyboard.insertText(value); };
	await send(request, 6, { username: "kim" });
	await page.goto("/");
	await fromRuleToAlert(page, act, fill);

	await act(drawer(page).getByRole("button", { name: "닫힘으로 변경" }));
	await expect(page.locator("#alert-state b")).toHaveText("닫힘");
	await page.keyboard.press("Escape");
	await expect(drawer(page)).toBeHidden();
	await expect(page.locator("#alerts-list a")).toBeFocused();
	await expect(page).toHaveURL(/#\/alerts\?rule_id=[0-9a-f-]{36}$/);
	await page.locator("#alerts-status-filter").focus();
	await page.keyboard.press("End"); // 닫힘
	// 앞의 목록도 한 줄이라 줄 수로는 새 목록인지 알 수 없다. 새 목록을 받아 그린 뒤에 줄로 옮긴다.
	const listed = page.waitForResponse((res) => /\/api\/v1\/alerts\?.*status=closed/.test(res.url()));
	await act(page.getByRole("button", { name: "조회" }));
	await listed;
	await expect(page.locator("#alerts-results")).not.toHaveAttribute("aria-busy");
	await expect(page).toHaveURL(/status=closed/);
	await expect(page.locator("#alerts-list li")).toHaveCount(1);

	await act(page.locator("#alerts-list a"));
	await act(drawer(page).getByRole("link", { name: "규칙 보기" }));
	await act(page.getByRole("button", { name: "규칙 삭제" }));
	await expect(page.getByRole("button", { name: "취소", exact: true })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(page.getByRole("dialog")).toBeHidden();
	await expect(page.getByRole("button", { name: "규칙 삭제" })).toBeFocused();
	await page.keyboard.press("Enter");
	await act(page.getByRole("dialog").getByRole("button", { name: "삭제" }));
	await expect(notice(page)).toContainText("규칙을 삭제했습니다");
	await expect(notice(page)).toBeFocused();
});

test("다른 곳에서 고친 규칙과 먼저 바뀐 Alert를 덮지 않는다", async ({ page, request }) => {
	await send(request, 5, { username: "kim" });
	const id = await create(request);
	await page.goto("/#/rules?id=" + id);
	await page.getByLabel("임계치").fill("4");
	await request.put("/api/v1/rules/" + id, { data: spec({ description: "다른 사람의 설명" }) });
	await page.getByRole("button", { name: "저장" }).click();
	await expect(page.locator("#rule-form-error")).toContainText("설명: 다른 사람의 설명");
	expect(await (await request.get("/api/v1/rules/" + id)).json()).toMatchObject({ threshold: 5, description: "다른 사람의 설명" });
	await page.getByRole("button", { name: "저장된 내용 불러오기" }).click();
	await page.getByLabel("임계치").fill("4");
	await page.getByRole("button", { name: "저장" }).click();
	await expect(notice(page)).toContainText("저장했습니다");
	expect(await (await request.get("/api/v1/rules/" + id)).json()).toMatchObject({ threshold: 4, description: "다른 사람의 설명", enabled: false });

	await page.getByRole("button", { name: "지금 실행…" }).click();
	await page.getByRole("button", { name: "실행", exact: true }).click();
	await expect(page.locator("#rule-check-status")).toHaveText("실행 결과: 임계치를 넘은 그룹 1개");
	await expect(page.locator("#rule-state")).toContainText("마지막 실행 성공");
	const { items: [alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
	await page.goto("/#/alerts?id=" + alert.id);
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await request.patch(`/api/v1/alerts/${alert.id}/status`, { data: { status: "closed" } });
	await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
	await expect(page.locator("#alert-notice")).toContainText("다른 곳에서 먼저 바뀌어");
	await expect(page.locator("#alert-state b")).toHaveText("닫힘");
	await expect(page.locator(`#alerts-list li[data-id="${alert.id}"]`)).toContainText("닫힘");
});

test("목록은 폭에 따라 줄을 나누고, 상세는 사실과 근거가 먼저이며 근거는 5건만 바로 보인다", async ({ page, request }) => {
	// 보통 값과 긴 값을 따로 본다. 긴 값은 줄바꿈해 끝까지 보여야 하고, 보통 값은 한 줄에 놓여야 한다.
	const long = "long-" + "가나다라-".repeat(16);
	const V6 = "2001:db8:85a3:8d3:1319:8a2e:370:7348";
	await send(request, 6, (i) => ({ username: "kim", host: "bastion-03", src_ip: i % 2 ? "192.0.2.7" : V6 }));
	await send(request, 5, { username: long });
	const id = await create(request, { name: "e2e " + source.slice(4, 12) });
	await request.post(`/api/v1/rules/${id}/run`);
	const row = (text) => page.locator("#alerts-list li").filter({ hasText: text });
	const box = async (locator) => locator.boundingBox();

	await page.setViewportSize({ width: 1920, height: 1080 });
	await page.goto("/#/alerts?rule_id=" + id);
	await expect(page.locator("#alerts-list li")).toHaveCount(2);
	expect((await box(page.locator("#alerts-results"))).width).toBe(1280);
	for (const [width, rows] of [[1920, 1], [1280, 1], [1100, 2], [800, 2], [375, 4]]) {
		await page.setViewportSize({ width, height: 900 });
		await expectNoSideScroll(page);
		// 보통 값: 한 줄 배치에서는 제목과 시각이 같은 줄이고, 그보다 좁으면 제목이 윗줄 전체다.
		const title = await box(row("kim").getByRole("link")), time = await box(row("kim").locator(".recent-time")), line = await box(row("kim"));
		if (rows === 1) {
			expect(Math.abs(title.y - time.y), `${width}px: 제목과 시각이 같은 줄`).toBeLessThan(4);
			expect(line.height).toBeLessThan(32);
		} else {
			expect(title.y + title.height, `${width}px: 제목이 시각보다 윗줄`).toBeLessThanOrEqual(time.y + 1);
			expect(title.x - line.x).toBeLessThan(16);
		}
		if (rows === 4) { // 제목 / 심각도·상태 / 시각·건수
			const severity = await box(row("kim").locator(".severity")), state = await box(row("kim").locator(".alert-status")), count = await box(row("kim").locator(".number"));
			expect(severity.y + severity.height).toBeLessThanOrEqual(time.y + 1);
			expect(Math.abs(state.x + state.width - (count.x + count.width)), "상태와 건수가 오른쪽 끝").toBeLessThan(2);
		}
		// 열 이름은 한 줄 배치에서만, 담당자 칸은 1280px부터다. 담당자가 없으면 "없음"이다.
		await expect(page.locator(".alerts-head")).toBeVisible({ visible: width >= 1101 });
		await expect(row("kim").locator(".alert-owner")).toBeVisible({ visible: width >= 1280 });
		if (width >= 1280) {
			await expect(row("kim").locator(".alert-owner")).toHaveText("담당자 없음"); // "담당자 "는 낭독기에만 읽힌다.
			const names = await page.locator(".alerts-head > span").evaluateAll((all) => all.filter((el) => el.offsetParent).map((el) => [el.textContent, Math.round(el.getBoundingClientRect().left)]));
			expect(names.map(([name]) => name)).toEqual(["만든 시각 ↓", "심각도", "제목", "담당자", "상태", "이벤트 수"]);
			const cells = await row("kim").locator("> :not(.alert-sub)").evaluateAll((all) => all.map((el) => Math.round(el.getBoundingClientRect().left)));
			expect(names.slice(0, 5).map(([, x]) => x), "열 이름이 칸의 위에 있다").toEqual(cells.slice(0, 5));
		}
		// 긴 값: 자르지 않고 줄바꿈한다.
		await expect(row("long-").getByRole("link")).toContainText(long);
		const longTitle = await box(row("long-").getByRole("link")), longLine = await box(row("long-"));
		expect(longTitle.x + longTitle.width).toBeLessThanOrEqual(longLine.x + longLine.width);
	}

	// 상세의 순서: 상태 → 사실 → 관련 검색 → 근거 → 담당자 → 메모
	for (const width of [1280, 375]) {
		await page.setViewportSize({ width, height: 800 });
		await row("kim").getByRole("link").click();
		await expect(drawer(page).locator(".evidence li")).toHaveCount(6);
		const tops = [];
		for (const part of ["#alert-state button", "#alert-body > dl", "#alert-related", "#alert-body .evidence >> nth=0", "#alert-assignee", "#alert-note"]) {
			tops.push((await box(drawer(page).locator(part).first())).y);
		}
		expect(tops, `${width}px`).toEqual([...tops].sort((a, b) => a - b));
		// 근거 6건: 5건이 보이고 하나는 접혀 있다.
		await expect(drawer(page).locator(".evidence li").filter({ visible: true })).toHaveCount(5);
		await expect(drawer(page)).toContainText("최근 6건입니다.");
		// 근거의 값은 주소가 짧든 길든 시각의 다음 줄, 같은 x에서 시작한다.
		const starts = await drawer(page).locator("#alert-body > div > .evidence > li").evaluateAll((items) => items.map((li) => {
			const facts = li.querySelector(".evidence-facts").getBoundingClientRect(), time = li.querySelector("summary .mono").getBoundingClientRect();
			return [Math.round(facts.left - time.left), facts.top >= time.bottom - 1, /2001:db8/.test(li.textContent)];
		}));
		expect(starts.map(([x, below]) => [x, below])).toEqual(starts.map(() => [0, true]));
		expect(new Set(starts.map(([, , v6]) => v6)).size, "IPv4와 IPv6가 모두 있다").toBe(2);
		expect((await box(drawer(page).locator(".evidence-more > summary"))).height, "누르는 자리").toBeGreaterThanOrEqual(28);
		const more = drawer(page).locator(".evidence-more > summary");
		await expect(more).toHaveText("나머지 1건 보기");
		await more.click();
		await expect(drawer(page).locator(".evidence li").filter({ visible: true })).toHaveCount(6);
		await expectNoSideScroll(page);
		await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();

		// 다시 열면 접혀 있고, 5건인 Alert에는 접는 줄이 없다. 긴 그룹 값도 상세에서 끝까지 보인다.
		await row("kim").getByRole("link").click();
		await expect(drawer(page).locator(".evidence li").filter({ visible: true })).toHaveCount(5);
		await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();
		await row("long-").getByRole("link").click();
		await expect(drawer(page).locator(".evidence li")).toHaveCount(5);
		await expect(drawer(page).locator(".evidence-more")).toHaveCount(0);
		await expect(drawer(page).locator("#alert-body > dl")).toContainText(long);
		await expectNoSideScroll(page);
		await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();
	}
});

for (const [device, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 812 } })) {
	test(`${device}: 저장하지 않은 메모와 담당자 입력은 줄에 표시되고 Alert를 바꿔도 남으며, 새로고침하기 전에 묻는다`, async ({ page, request }) => {
		await page.setViewportSize(viewport);
		await send(request, 5, { username: "kim" });
		await send(request, 5, { username: "lee" });
		const id = await create(request, { name: "e2e " + source.slice(4, 12) });
		await request.post(`/api/v1/rules/${id}/run`);
		const { items } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
		const kim = items.find((item) => item.group_key.includes("kim"));
		await request.patch(`/api/v1/alerts/${kim.id}/assignee`, { data: { assignee: "원래 담당" } });
		const asked = []; // 떠나기 전에 브라우저가 물은 횟수
		page.on("dialog", (dialog) => { asked.push(dialog.type()); dialog.accept(); });
		const row = (text) => page.locator("#alerts-list li").filter({ hasText: text });
		const input = drawer(page).getByLabel("담당자", { exact: true }), note = drawer(page).getByLabel("새 메모");
		const close = () => drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();
		const NOTE = "저장하지 않은 메모 있음", NAME = "저장하지 않은 담당자 입력 있음";

		await page.goto("/#/alerts?rule_id=" + id);
		await expect(page.locator("#alerts-list li")).toHaveCount(2);
		await page.reload();
		await expect(page.locator("#alerts-list li")).toHaveCount(2);
		expect(asked, "쓴 글이 없으면 묻지 않는다").toEqual([]);

		// 메모 입력란은 비어 있어도 3줄이고, 상세의 상태에 목록과 같은 표시가 있다.
		await row("kim").getByRole("link").click();
		await expect(input).toHaveValue("원래 담당");
		const lines = await note.evaluate((el) => (el.getBoundingClientRect().height - 8) / parseFloat(getComputedStyle(el).lineHeight));
		expect(lines).toBeGreaterThan(2.9);
		expect(lines).toBeLessThan(3.2);
		expect(await page.locator("#alert-state b").evaluate((el) => [el.className, getComputedStyle(el, "::before").width])).toEqual(["alert-status status-open", "16px"]);
		expect((await drawer(page).boundingBox()).x).toBeGreaterThanOrEqual(0);

		await note.fill("쓰던 메모");
		await input.fill("고치던 이름");
		await close();
		await expect(row("kim")).toContainText(NOTE);
		await expect(row("kim")).toContainText(NAME);
		await expect(row("kim")).toContainText("담당자 원래 담당");
		await expect(row("lee").locator(".alert-draft").filter({ visible: true })).toHaveCount(0);
		await expectNoSideScroll(page);

		// 다른 Alert에는 섞이지 않는다. 그사이 다른 곳에서 담당자가 바뀐다.
		await row("lee").getByRole("link").click();
		await expect(page.locator("#alert-assigned")).toHaveText("(없음)");
		await expect(note).toHaveValue("");
		await expect(input).toHaveValue("");
		await close();
		await request.patch(`/api/v1/alerts/${kim.id}/assignee`, { data: { assignee: "다른 곳의 담당 " + HTML } });
		await row("kim").getByRole("link").click();
		await expect(page.locator("#alert-assigned")).toHaveText("다른 곳의 담당 " + HTML);
		await expect(note).toHaveValue("쓰던 메모");
		await expect(input).toHaveValue("고치던 이름");
		await expect(page.locator("#alert-assignee-status")).toHaveText(`저장하지 않은 담당자 입력을 되살렸습니다. 그사이 다른 곳에서 담당자가 바뀌었습니다. 지금 저장된 담당자는 다른 곳의 담당 ${HTML}입니다.`);
		await expect(row("kim")).toContainText("담당자 다른 곳의 담당");
		await expectNoSideScroll(page);

		// 새로고침하면 묻고, 새로 읽은 화면에는 글이 없다.
		await page.reload();
		expect(asked).toEqual(["beforeunload"]);
		await expect(page.locator("#alerts-list li")).toHaveCount(2);
		await expect(page.locator("#alerts-list .alert-draft").filter({ visible: true })).toHaveCount(0);

		// 일부러 비운 담당자만 있어도 표시하고 묻는다. 다녀와도 비어 있다. 새로 읽어도 주소의 상세는 열려 있다.
		await expect(input).toHaveValue("다른 곳의 담당 " + HTML);
		await expect(note).toHaveValue("");
		await input.fill("");
		await close();
		await expect(row("kim")).toContainText(NAME);
		await expect(row("kim")).not.toContainText(NOTE);
		await row("lee").getByRole("link").click();
		await expect(page.locator("#alert-assigned")).toHaveText("(없음)");
		await close();
		await row("kim").getByRole("link").click();
		await expect(page.locator("#alert-assigned")).toHaveText("다른 곳의 담당 " + HTML);
		await expect(input).toHaveValue("");
		await page.reload();
		expect(asked).toEqual(["beforeunload", "beforeunload"]);
		await expect(page.locator("#app-root img")).toHaveCount(0);
	});
}

test("1280px부터 상세는 목록 옆에 열리고, 앞뒤 버튼과 뒤로 가기로 Alert를 옮기며, 조회하면 닫힌다", async ({ page, request }) => {
	for (const username of ["kim", "lee", "park"]) await send(request, 5, { username });
	const id = await create(request, { name: "e2e " + source.slice(4, 12) });
	await request.post(`/api/v1/rules/${id}/run`);
	const rows = page.locator("#alerts-list li"), links = page.locator("#alerts-list a");
	const box = (locator) => locator.boundingBox();
	const modal = () => drawer(page).evaluate((el) => el.matches(":modal"));
	const position = page.locator("#alert-position"), next = page.getByRole("button", { name: "다음 Alert" }), prev = page.getByRole("button", { name: "앞 Alert" });
	const opened = () => page.evaluate(() => new URLSearchParams(location.hash.split("?")[1]).get("id"));

	await page.setViewportSize({ width: 1280, height: 800 });
	await page.goto("/#/alerts?rule_id=" + id);
	await expect(rows).toHaveCount(3);
	const ids = await rows.evaluateAll((all) => all.map((li) => li.dataset.id));

	// 마우스로 누르면 옆에 열리고 focus는 줄에 남는다. 목록은 이벤트 수와 담당자 칸을 빼고 한 줄을 지킨다.
	const top = (await box(rows.nth(0))).y;
	await expect(rows.nth(0).locator(".number")).toBeVisible();
	await links.nth(0).click();
	await expect(drawer(page)).toBeVisible();
	expect(await modal()).toBe(false);
	await expect(position).toHaveText("1 / 3");
	await expect(links.nth(0)).toHaveAttribute("aria-current", "true");
	await expect(links.nth(0)).toBeFocused();
	await expect(prev).toBeDisabled();
	expect(Math.abs((await box(rows.nth(0))).y - top), "누른 줄의 자리").toBeLessThanOrEqual(1);
	const side = await box(drawer(page)), list = await box(page.locator("#alerts-list"));
	expect(side.width).toBe(440);
	expect(side.x).toBeGreaterThanOrEqual(list.x + list.width);
	const title = await box(links.nth(0)), time = await box(rows.nth(0).locator(".recent-time"));
	expect(Math.abs(title.y - time.y), "제목과 시각이 같은 줄").toBeLessThan(4);
	await expect(rows.nth(0).locator(".number")).toBeHidden();
	await expect(rows.nth(0).locator(".alert-owner")).toBeHidden();
	await expect(page.locator(".alerts-head")).toHaveText(/^만든 시각 ↓\s*심각도\s*제목\s*상태$/, { useInnerText: true });
	const input = await box(drawer(page).getByLabel("담당자", { exact: true })), save = await box(drawer(page).getByRole("button", { name: "담당자 저장" }));
	expect(Math.abs(input.y + input.height / 2 - (save.y + save.height / 2)), "담당자 입력란과 버튼이 한 줄").toBeLessThan(4);
	await expectNoSideScroll(page);

	// 옆 상세가 열려 있어도 다른 줄을 누를 수 있다. ∧∨는 주소를 바꾸고 뒤로 가기가 앞에 보던 Alert로 돌아간다.
	await links.nth(1).click();
	await expect(position).toHaveText("2 / 3");
	expect(await opened()).toBe(ids[1]);
	await next.click();
	await expect(position).toHaveText("3 / 3");
	await expect(next).toBeDisabled();
	await expect(links.nth(2)).toHaveAttribute("aria-current", "true");
	expect(await opened()).toBe(ids[2]);
	await prev.click();
	await expect(position).toHaveText("2 / 3");
	await expect(prev).toBeFocused();
	await page.goBack();
	await expect(position).toHaveText("3 / 3");
	await expect(page.locator("#alert-state b")).toBeVisible();

	// 키보드: Enter로 열면 focus가 상세로 가고, Esc는 보던 줄로 돌려준다.
	await links.nth(0).focus();
	await page.keyboard.press("Enter");
	await expect(position).toHaveText("1 / 3");
	await expect(drawer(page).getByRole("button", { name: "상세 닫기", exact: true })).toBeFocused();
	await page.keyboard.press("Escape");
	await expect(drawer(page)).toBeHidden();
	await expect(links.nth(0)).toBeFocused();
	await expect(page.locator("#alerts-list [aria-current]")).toHaveCount(0);

	// 1600px부터는 480px이고 목록은 한 줄 배치다. 1279px은 모달이다.
	// 폭이 바뀐 것은 브라우저가 조금 뒤에 알린다. 그래서 바뀐 모습을 기다려 읽는다.
	await links.nth(0).click();
	await expect(drawer(page)).toBeVisible();
	await page.setViewportSize({ width: 1600, height: 900 });
	await expect.poll(async () => (await box(drawer(page))).width).toBe(480);
	expect(Math.abs((await box(links.nth(0))).y - (await box(rows.nth(0).locator(".recent-time"))).y), "제목과 시각이 같은 줄").toBeLessThan(4);
	await expectNoSideScroll(page);
	// 폭을 넘나들어도 쓰던 메모가 상세 안의 같은 자리에 있다.
	const note = drawer(page).getByLabel("새 메모");
	const inside = async () => (await box(note)).y - (await box(drawer(page))).y;
	await page.setViewportSize({ width: 1280, height: 800 });
	await expect.poll(async () => (await box(drawer(page))).width).toBe(440);
	await note.fill("쓰던 메모");
	// 맨 아래까지 내리면 모달에서 보이는 높이가 늘어 스크롤이 끝에 걸린다. 양쪽 폭에서 여유가 있는 자리에서 잰다.
	const room = () => drawer(page).evaluate((el) => [Math.round(el.scrollTop), Math.round(el.scrollHeight - el.clientHeight - el.scrollTop)]); // 위와 아래에 남은 스크롤
	await drawer(page).evaluate((el) => { el.scrollTop = el.scrollHeight - el.clientHeight - 120; });
	expect((await room())[0]).toBeGreaterThan(0);
	expect((await room())[1]).toBeGreaterThan(100);
	const at = await inside();
	await page.setViewportSize({ width: 1279, height: 800 });
	await expect.poll(modal).toBe(true);
	await expect(drawer(page)).toBeVisible();
	await expect(position).toHaveText("1 / 3");
	await expect(note).toBeFocused();
	for (const left of await room()) expect(left, "모달에서도 스크롤이 끝에 걸리지 않는다").toBeGreaterThan(0);
	expect(Math.abs(await inside() - at), "모달에서 메모 입력란의 자리").toBeLessThanOrEqual(2);
	await page.setViewportSize({ width: 1280, height: 800 });
	await expect.poll(modal).toBe(false);
	expect(Math.abs(await inside() - at), "옆 상세로 돌아온 뒤 메모 입력란의 자리").toBeLessThanOrEqual(2);
	await expect(note).toHaveValue("쓰던 메모");
	await note.fill("");

	// 상태를 바꿔 조건에서 벗어난 줄은 조회할 때까지 남는다. 조회하면 상세가 닫힌다. 같은 조건이어도 다시 읽는다.
	await page.locator("#alerts-status-filter").selectOption("open");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(drawer(page)).toBeHidden();
	await expect(rows).toHaveCount(3);
	await links.nth(0).click();
	await drawer(page).getByRole("button", { name: "조사 중으로 변경" }).click();
	await expect(page.locator("#alert-state b")).toHaveText("조사 중");
	await expect(rows).toHaveCount(3);
	await expect(rows.nth(0).locator(".alert-status")).toHaveText("조사 중");
	await expect(position).toHaveText("1 / 3");
	const listed = page.waitForResponse((res) => /\/api\/v1\/alerts\?.*status=open/.test(res.url()));
	await page.getByRole("button", { name: "조회" }).click();
	await listed;
	await expect(drawer(page)).toBeHidden();
	await expect(rows).toHaveCount(2);
	await expectNoSideScroll(page);

	// 지금 목록에 없는 Alert를 주소로 열면 위치와 앞뒤 버튼이 없다.
	await page.goto(`/#/alerts?rule_id=${id}&status=open&id=${ids[0]}`);
	await expect(page.locator("#alert-state b")).toHaveText("조사 중");
	await expect(rows).toHaveCount(2);
	await expect(position).toBeHidden();
	await expect(next).toBeHidden();
	await expect(prev).toBeHidden();
});

for (const [name, viewport, stuck] of [["옆 상세", { width: 1280, height: 600 }, true], ["모달", { width: 375, height: 600 }, true], ["낮은 창", { width: 375, height: 559 }, false]]) {
	test(`${name}: 메모까지 내려가 있어도 상세 위쪽의 안내가 머리 아래에 보이고 focus를 가리지 않는다`, async ({ page, request }) => {
		await page.setViewportSize(viewport);
		for (const username of ["kim", "lee", "park"]) await send(request, 6, { username });
		const id = await create(request, { name: "e2e " + source.slice(4, 12) });
		await request.post(`/api/v1/rules/${id}/run`);
		const { items: [, alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json(); // 가운데 줄이라 ∧∨를 둘 다 쓸 수 있다.
		await page.goto(`/#/alerts?rule_id=${id}&id=${alert.id}`);
		await expect(page.locator("#alert-position")).toHaveText("2 / 3");
		const note = drawer(page).getByLabel("새 메모"), notice = page.locator("#alert-notice"), header = drawer(page).locator("header");
		const box = (locator) => locator.boundingBox();
		await expect(page.locator("#alert-state b")).toHaveText("열림");

		// 다른 곳에서 먼저 닫아 409 안내가 뜬다.
		await request.patch(`/api/v1/alerts/${alert.id}/status`, { data: { status: "closed" } });
		await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
		await expect(notice).toContainText("다른 곳에서 먼저 바뀌어");
		await expect(page.locator("#alert-state b")).toHaveText("닫힘");
		await note.focus();
		await drawer(page).evaluate((el) => { el.scrollTop = el.scrollHeight; });
		const head = await box(header);
		if (!stuck) {
			await expect(notice).not.toBeInViewport();
			expect(await notice.evaluate((el) => getComputedStyle(el).scrollMarginTop), "붙지 않을 때는 여백을 되돌리지 않는다").toBe("0px");
			return;
		}
		await expect(notice).toBeInViewport();
		const stuckAt = await box(notice);
		expect(Math.abs(stuckAt.y - (head.y + head.height)), "머리 바로 아래").toBeLessThanOrEqual(1);
		expect(stuckAt.height, "3줄까지").toBeLessThanOrEqual(64);
		await expect(note).toBeInViewport();

		// 붙은 머리 안의 버튼에 focus가 가도 본문이 움직이지 않는다. 메모에서 Shift+Tab으로 돌아 닫기까지 간 것과 같다.
		const scrolled = await drawer(page).evaluate((el) => el.scrollTop);
		expect(scrolled).toBeGreaterThan(0);
		for (const button of ["#alert-close", "#alert-next", "#alert-prev"]) {
			await expect(page.locator(button)).toBeEnabled();
			await page.locator(button).evaluate((el) => el.focus());
			await expect(page.locator(button)).toBeFocused();
			expect(await drawer(page).evaluate((el) => el.scrollTop), button).toBe(scrolled);
		}
		await expect(note).toBeInViewport({ ratio: 1 });
		await note.focus();

		// 뒤에서부터 Shift+Tab으로 돌아도 focus가 온 요소가 머리와 안내에 가리지 않는다.
		const hidden = [];
		let visited = 0;
		for (let i = 0; i < 40; i++) {
			await page.keyboard.press("Shift+Tab");
			const result = await drawer(page).evaluate((dialog) => {
				const el = document.activeElement, bar = document.querySelector("#alert-notice").getBoundingClientRect();
				if (!dialog.contains(el) || el === dialog) return "out";
				if (dialog.querySelector("header").contains(el)) return "head";
				return el.getBoundingClientRect().top < bar.bottom - 1 ? el.id || el.textContent : "";
			});
			if (result === "out" || result === "head") break;
			visited++;
			if (result) hidden.push(result);
		}
		expect(visited, "본문의 조작을 돌았다").toBeGreaterThanOrEqual(8);
		expect(hidden).toEqual([]);

		// 메모까지 내린 채 다시 읽으면 "Alert를 불러오는 중…"이 보이고 제목은 그대로다.
		await note.focus();
		await drawer(page).evaluate((el) => { el.scrollTop = el.scrollHeight; });
		const title = await page.locator("#alert-title").textContent();
		let release;
		await page.route(`**/api/v1/alerts/${alert.id}`, async (route) => { await new Promise((resolve) => { release = resolve; }); await route.continue(); }, { times: 1 });
		await page.evaluate(() => { MiniSIEM.go("alerts", location.hash.split("?")[1]); }); // 같은 주소로 다시 온다.
		const loading = drawer(page).getByText("Alert를 불러오는 중…");
		await expect(loading).toBeInViewport();
		expect(Math.abs((await box(loading)).y - (head.y + head.height))).toBeLessThanOrEqual(1);
		await expect(page.locator("#alert-title")).toHaveText(title);
		await expect(note).toBeInViewport();
		await expect.poll(() => typeof release).toBe("function");
		release();
		await expect(page.locator("#alert-state b")).toHaveText("닫힘");
		await expectNoSideScroll(page);
	});
}

test("긴 목록의 아래쪽 줄을 옆 상세로 연 뒤 상세 안에서 Tab하거나 상태를 바꿔도 목록이 움직이지 않는다", async ({ page, request }) => {
	// 옆 상세를 열어도 줄이 한 줄(28px)이라, 600px 창에서 문서가 스크롤되려면 줄이 30개는 있어야 한다.
	for (let i = 0; i < 30; i++) await send(request, 5, { username: "user-" + i });
	const id = await create(request, { name: "e2e " + source.slice(4, 12) });
	await request.post(`/api/v1/rules/${id}/run`);
	await page.setViewportSize({ width: 1280, height: 600 });
	await page.goto("/#/alerts?rule_id=" + id);
	const rows = page.locator("#alerts-list li");
	await expect(rows).toHaveCount(30);
	await rows.last().getByRole("link").click();
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await expect(page.locator("#alert-related a")).toBeVisible();
	const scrollY = () => page.evaluate(() => Math.round(scrollY));
	const start = await scrollY();
	expect(start, "문서를 내린 자리").toBeGreaterThan(100);

	// 맨 위 줄의 "메모"를 누르면 상세 안만 그 제목으로 가고 문서는 그대로다.
	expect(await drawer(page).locator("#alert-glance button").evaluateAll((all) => Math.min(...all.map((el) => el.getBoundingClientRect().height))), "누를 곳의 높이").toBeGreaterThanOrEqual(24);
	await drawer(page).locator("#alert-glance button").last().click();
	await expect(drawer(page).locator("#alert-notes-title")).toBeFocused();
	expect(await drawer(page).evaluate((el) => el.scrollTop), "상세 안은 내려간다").toBeGreaterThan(0);
	expect(await scrollY(), "맨 위 줄의 링크").toBe(start);
	await drawer(page).evaluate((el) => { el.scrollTop = 0; });

	// 상세의 조작을 Tab으로 돈다. 문서는 그대로이고 상세 안만 스크롤한다.
	await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).focus();
	const seen = new Set();
	for (let i = 0; i < 20; i++) { // 맨 위 줄의 버튼 셋과 근거의 줄이 Tab 순서에 더해졌다.
		await page.keyboard.press("Tab");
		const where = await page.evaluate(() => document.querySelector("#alert-drawer").contains(document.activeElement) ? document.activeElement.id || document.activeElement.textContent : "");
		if (!where) break;
		seen.add(where);
		expect(await scrollY(), where).toBe(start);
	}
	expect(seen.size).toBeGreaterThanOrEqual(6);
	expect(await drawer(page).evaluate((el) => el.scrollTop)).toBeGreaterThan(0);

	// 본문을 내린 채 상태를 바꾸면 안내로 focus가 가도 문서와 본문이 그대로다.
	const button = drawer(page).getByRole("button", { name: "조사 중으로 변경" });
	let release;
	await page.route("**/status", async (route) => { await new Promise((resolve) => { release = resolve; }); await route.continue(); }, { times: 1 });
	await button.focus();
	await page.keyboard.press("Enter");
	await drawer(page).evaluate((el) => { el.scrollTop = 200; });
	await expect.poll(() => typeof release).toBe("function");
	release();
	await expect(page.locator("#alert-notice")).toHaveText("상태를 바꿨습니다.");
	await expect(page.locator("#alert-notice")).toBeFocused();
	await expect(page.locator("#alert-notice")).toBeInViewport();
	expect(await scrollY()).toBe(start);
	expect(await drawer(page).evaluate((el) => el.scrollTop)).toBe(200);
	await expect(rows.last().getByRole("link")).toHaveAttribute("aria-current", "true");
});

test("같은 Alert를 다시 읽어도 보던 메모 입력란이 화면 밖으로 나가지 않는다", async ({ page, request }) => {
	// 본문이 담당자와 메모의 위에 있다. 다시 읽을 때 본문을 먼저 비우면 상세가 짧아져 맨 위로 튄다.
	await page.setViewportSize({ width: 1280, height: 800 });
	await send(request, 6, { username: "kim" });
	const id = await create(request, { name: "e2e " + source.slice(4, 12) });
	await request.post(`/api/v1/rules/${id}/run`);
	const { items: [alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
	await page.goto(`/#/alerts?rule_id=${id}&id=${alert.id}`);
	const note = drawer(page).getByLabel("새 메모");
	const scrolled = () => drawer(page).evaluate((el) => el.scrollTop);
	const box = (locator) => locator.boundingBox();
	await expect(drawer(page).locator(".evidence li")).toHaveCount(6);

	// 저장 결과를 몰라 다시 읽는다. 메모가 있는지 확인하라는 안내이므로 메모가 보여야 한다.
	await page.route("**/notes", async (route) => { await route.fetch(); await route.abort(); }, { times: 1 });
	await note.fill("끊긴 메모");
	await drawer(page).getByRole("button", { name: "메모 저장" }).click();
	const again = drawer(page).locator("#alert-note-error").getByRole("button", { name: "Alert 다시 읽기" });
	await again.scrollIntoViewIfNeeded();
	expect(await scrolled()).toBeGreaterThan(0);
	await again.click();
	await expect(drawer(page).locator("#alert-notes li")).toHaveCount(1);
	await expect(page.locator("#alert-related a")).toBeVisible(); // 본문을 다 그린 뒤
	expect(await scrolled()).toBeGreaterThan(0);
	await expect(note).toBeInViewport({ ratio: 1 });
	await expect(drawer(page).locator("#alert-notes li")).toBeInViewport();
	await expect(note).toHaveValue("끊긴 메모");

	// 메모를 입력하는 중에 상태 변경이 409로 끝난다. 입력란이 focus를 가진 채 그 자리에 있다.
	await request.patch(`/api/v1/alerts/${alert.id}/status`, { data: { status: "closed" } });
	let release;
	await page.route("**/status", async (route) => { await new Promise((resolve) => { release = resolve; }); await route.continue(); }, { times: 1 });
	await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
	await note.click();
	await page.keyboard.type(" 그리고 쓰는 중");
	await note.evaluate((el) => el.scrollIntoView({ block: "center" }));
	const before = await box(note);
	expect(await scrolled()).toBeGreaterThan(0);
	await expect.poll(() => typeof release).toBe("function");
	release();
	await expect(page.locator("#alert-notice")).toContainText("다른 곳에서 먼저 바뀌어");
	await expect(page.locator("#alert-state b")).toHaveText("닫힘");
	await expect(page.locator("#alert-related a")).toBeVisible();
	await expect(note).toBeFocused();
	await expect(note).toHaveValue("끊긴 메모 그리고 쓰는 중");
	expect(Math.abs((await box(note)).y - before.y), "메모 입력란의 자리").toBeLessThanOrEqual(1);
	await note.fill("");
});

for (const [device, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 812 } })) {
	test(`${device}: 담당자를 적고 메모를 덧붙이면 다른 화면에서도 보이고, 끊긴 저장은 다시 읽어 확인한다`, async ({ page, request }) => {
		await page.setViewportSize(viewport);
		await send(request, 5, { username: "kim" });
		const id = await create(request);
		await request.post(`/api/v1/rules/${id}/run`);
		const { items: [alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
		await page.goto(`/#/alerts?rule_id=${id}&id=${alert.id}`);
		const assignee = HTML + "담".repeat(40), body = "첫 줄 " + HTML + "\n  둘째 줄 " + "m".repeat(300);
		const input = drawer(page).getByLabel("담당자", { exact: true }), note = drawer(page).getByLabel("새 메모");
		await input.fill(assignee);
		await input.press("Enter");
		await expect(page.locator("#alert-assignee-status")).toHaveText("담당자를 저장했습니다.");
		await expect(page.locator("#alert-assigned")).toHaveText(assignee);
		await note.fill(body);
		await drawer(page).getByRole("button", { name: "메모 저장" }).click();
		await expect(page.locator("#alert-note-status")).toHaveText("메모를 저장했습니다.");
		await expect(note).toHaveValue("");
		await expect(note).toBeInViewport();

		// 글을 끌어 고르다 패널 바깥에서 놓아도 닫히지 않는다. 좁은 화면에는 바깥이 없다.
		if (device === "desktop") {
			await input.fill("고치던 이름");
			const box = await input.boundingBox();
			await page.mouse.move(box.x + 60, box.y + box.height / 2);
			await page.mouse.down();
			await page.mouse.move(100, box.y + box.height / 2, { steps: 5 });
			await page.mouse.up();
			await expect(drawer(page)).toBeVisible();
			await expect(input).toHaveValue("고치던 이름");
		}

		// 쓰는 중에 상태를 바꾸고, 다른 사람이 메모를 쓰고, 규칙이 다시 탐지한다.
		await note.fill("쓰던 메모");
		await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
		await expect(page.locator("#alert-state b")).toHaveText("닫힘");
		await expect(note).toHaveValue("쓰던 메모");
		expect((await request.post(`/api/v1/alerts/${alert.id}/notes`, { data: { body: "다른 사람" } })).status()).toBe(201);
		await request.post(`/api/v1/rules/${id}/run`);

		// 서버는 저장했지만 응답은 오지 않는다.
		await page.route("**/notes", async (route) => { await route.fetch(); await route.abort(); }, { times: 1 });
		await drawer(page).getByRole("button", { name: "메모 저장" }).click();
		await expect(page.locator("#alert-note-error")).toContainText("저장됐는지 알 수 없음");
		await expectNoSideScroll(page);
		await drawer(page).getByRole("button", { name: "Alert 다시 읽기" }).click();
		await expect(page.locator("#alert-notes li")).toHaveCount(3);
		expect(await page.locator("#alert-notes p").evaluateAll((all) => all.map((el) => el.innerText))).toEqual([body, "다른 사람", "쓰던 메모"]);
		await expectNoSideScroll(page);

		if (device === "desktop") {
			await page.mouse.click(100, 400); // 옆 상세는 메뉴나 목록의 빈 곳을 눌러도 닫히지 않는다.
			await page.locator("#alerts-status").click();
			await expect(drawer(page)).toBeVisible();
			await page.setViewportSize({ width: 1279, height: 800 }); // 1280px부터는 목록 옆이라 바깥이 없다.
			await expect.poll(() => drawer(page).evaluate((el) => el.matches(":modal"))).toBe(true); // 폭이 바뀐 것은 조금 뒤에 안다.
			await page.mouse.click(100, 400); // 바깥을 누르면 닫힌다.
		}
		else await drawer(page).getByRole("button", { name: "상세 닫기", exact: true }).click();
		await expect(drawer(page)).toBeHidden();
		await expect(page.locator("#alerts-list li")).toContainText("담당자 " + assignee);
		await expectNoSideScroll(page);
		await page.reload();
		await expect(page.locator("#alerts-list li")).toContainText("담당자 " + assignee);
		await page.locator("#alerts-list a").click();
		await expect(page.locator("#alert-notes li")).toHaveCount(3);
		await expect(page.locator("#alert-assigned")).toHaveText(assignee);
		await expect(page.locator("#app-root img")).toHaveCount(0);
	});
}

test("켜기와 저장이 겹쳐도 성공으로 알린 것은 모두 남는다", async ({ page, request }) => {
	const id = await create(request);
	const stored = async () => (await request.get("/api/v1/rules/" + id)).json();
	// PUT을 붙잡아 두고 그사이 다른 작업을 누른다.
	let release, held;
	await page.route("**/api/v1/rules/" + id, async (route) => {
		if (route.request().method() === "PUT") {
			held();
			await new Promise((resolve) => { release = resolve; });
		}
		await route.continue();
	});
	const hold = async (press) => {
		const reached = new Promise((resolve) => { held = resolve; });
		await press();
		await reached;
	};
	const save = page.getByRole("button", { name: "저장", exact: true });
	const toggle = page.getByRole("switch");
	await page.goto("/#/rules?id=" + id);

	await hold(() => toggle.click());
	await page.getByLabel("임계치").fill("9");
	await expect(save).toBeDisabled();
	await expect(page.locator("#rule-working")).toContainText("켜는 중");
	release();
	await expect(notice(page)).toContainText("켰습니다");
	await hold(() => save.click());

	// 저장하는 중에 다른 화면을 거쳐 목록으로 간다.
	await page.getByRole("link", { name: "Search", exact: true }).click();
	await page.getByRole("link", { name: "Rules", exact: true }).click();
	const row = page.locator(`#rules-list li[data-id="${id}"]`);
	await expect(row.getByRole("switch")).toHaveText("저장하는 중…");
	await row.getByRole("switch").click({ force: true });
	await expect(notice(page)).toContainText("저장하는 중");
	release();
	await expect(row).toContainText("9건 이상");
	expect(await stored()).toMatchObject({ enabled: true, threshold: 9 });
});

test("1280px부터 시험은 폼 옆에 남고, 긴 결과를 Tab으로 돌아도 문서가 움직이지 않으며, 긴 검색식이 폼을 밀어내지 않는다", async ({ page, request }) => {
	await send(request, 30, (i) => ({ username: "user-" + i, host: "many-groups", process_name: "proc-" + i })); // 같은 source를 쓰는 다른 검사의 이벤트와 섞이지 않게 한다.
	const query = `source=${source} host=many-groups`;
	const id = await create(request, { threshold: 1, query });
	const box = (selector) => page.locator(selector).evaluate((el) => el.getBoundingClientRect().toJSON());
	const scrollY = () => page.evaluate(() => Math.round(scrollY));
	for (const height of [600, 800]) {
		await page.setViewportSize({ width: 1280, height });
		await page.goto("/#/rules?id=" + id);
		await page.evaluate(() => scrollTo(0, 0)); // 브라우저가 다시 읽기 전의 스크롤 자리를 되살린다. 앞 차례에서 끝까지 내린 자리가 남지 않게 한다.
		await page.reload(); // 앞에서 고친 검색식을 되살리지 않는다.
		await expect(page.getByLabel("검색식")).toHaveValue(query);
		expect(await scrollY(), "시작하는 자리").toBe(0);
		const form = await box("#rule-form"), check = await box("#rule-check");
		expect(check.left, "폼 옆").toBeGreaterThan(form.right);
		expect(Math.abs(check.top - form.top)).toBeLessThanOrEqual(1);
		expect(check.bottom, "붙기 전에도 화면 안").toBeLessThanOrEqual(height);

		// 결과가 길면 패널 안에서 스크롤한다. focus가 옮겨 가도 문서는 그대로이고 focus는 패널 안에서 보인다.
		await page.getByRole("button", { name: "미리보기" }).click();
		await expect(page.locator("#rule-check-status")).toContainText("임계치를 넘은 그룹 30개");
		expect(await scrollY()).toBe(0);
		expect((await box("#rule-check")).bottom).toBeLessThanOrEqual(height);
		for (let i = 0; i < 30; i++) {
			await page.keyboard.press("Tab");
			const seen = await page.evaluate(() => {
				const check = document.querySelector("#rule-check").getBoundingClientRect(), at = document.activeElement.getBoundingClientRect();
				return document.activeElement.closest(".detections") && at.top >= check.top && at.bottom <= check.bottom && at.bottom <= innerHeight;
			});
			expect(seen, "결과의 " + (i + 1) + "번째 링크").toBe(true);
			expect(await scrollY()).toBe(0);
		}
		expect(await page.locator("#rule-check").evaluate((el) => el.scrollTop)).toBeGreaterThan(0);

		// 폼을 끝까지 내려도 시험은 머리글 아래에 남는다.
		await page.getByLabel("검색식").fill(query + " " + "message=aaaa ".repeat(200));
		await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
		expect(await scrollY()).toBeGreaterThan(0);
		const stuck = await box("#rule-check"), header = await box(".app-header");
		expect(stuck.top).toBeGreaterThanOrEqual(header.bottom);
		expect(stuck.bottom).toBeLessThanOrEqual(height);
		await expectNoSideScroll(page);
	}

	// 끊을 곳이 없는 긴 검색식도 묶음을 넓히지 않는다.
	await page.getByLabel("검색식").fill("username=" + "x".repeat(2000));
	for (const width of [1280, 1279, 375]) {
		await page.setViewportSize({ width, height: 800 });
		await expectNoSideScroll(page);
		const form = await box("#rule-form");
		for (const group of await page.locator(".rule-group").all()) expect((await group.boundingBox()).width).toBeLessThanOrEqual(form.width);
	}
	// 건수 글이 길어도(서로 다른 값을 셀 때) 그룹 이름의 칸이 남는다.
	const counted = await create(request, { name: name + " distinct", threshold: 1, query, distinct_field: "process_name" });
	for (const width of [1280, 375]) {
		await page.setViewportSize({ width, height: 800 });
		await page.goto("/#/rules?id=" + counted);
		await page.getByRole("button", { name: "미리보기" }).click();
		const row = page.locator(".detections li").first();
		await expect(row.locator(".number")).toContainText("서로 다른 process_name 1개 · 이벤트 1건");
		const list = await box(".detections"), group = await row.locator("a, span").first().boundingBox();
		expect(group.width, "그룹 이름의 칸").toBeGreaterThanOrEqual(list.width / 2 - 13); // 간격 12px
		await expectNoSideScroll(page);
	}
	// 1279px 이하에서는 폼 아래다.
	await page.setViewportSize({ width: 1279, height: 800 });
	expect((await box("#rule-check")).top).toBeGreaterThan((await box("#rule-form")).bottom);
	expect(await page.locator("#rule-check").evaluate((el) => getComputedStyle(el).position)).toBe("static");
});

test("스위치는 진행 중에도 focus를 잃지 않고, forced-colors에서도 켜짐과 꺼짐의 모양이 다르다", async ({ page, request }) => {
	const id = await create(request);
	await page.goto("/#/rules");
	const toggle = page.locator(`#rules-list li[data-id="${id}"]`).getByRole("switch");
	const shape = () => toggle.evaluate((el) => { const style = getComputedStyle(el, "::before"); return style.backgroundImage + " " + style.backgroundColor; });
	await expect(toggle).toHaveText("꺼짐");
	expect((await toggle.boundingBox()).height).toBeGreaterThanOrEqual(24);
	const off = await shape();
	let release;
	await page.route("**/api/v1/rules/" + id, async (route) => {
		if (route.request().method() === "PUT" && !release) await new Promise((resolve) => { release = resolve; }); // 첫 PUT만 붙든다.
		await route.continue();
	});
	await toggle.focus();
	await page.keyboard.press("Enter");
	await expect(toggle).toHaveText("켜는 중…");
	await expect(toggle).toHaveAttribute("aria-disabled", "true");
	await expect(toggle).toBeFocused();
	expect(await toggle.evaluate((el) => getComputedStyle(el, "::before").opacity)).toBe("0.45");
	await expect.poll(() => typeof release).toBe("function");
	release();
	await expect(toggle).toHaveText("켜짐");
	await expect(toggle).toBeFocused();
	expect(await shape()).not.toBe(off);

	await page.emulateMedia({ forcedColors: "active" });
	const on = await shape();
	await toggle.click();
	await expect(toggle).toHaveText("꺼짐");
	expect(await shape(), "forced-colors").not.toBe(on);
	await expectNoSideScroll(page);
});

test("좁은 화면에서 끊을 곳이 없는 긴 값의 오류도 옆으로 넘치지 않는다", async ({ page, request }) => {
	await page.setViewportSize({ width: 375, height: 812 });
	const id = await create(request);
	await page.goto("/#/rules?id=" + id);
	await page.getByLabel("임계치").fill("4");
	await request.put("/api/v1/rules/" + id, { data: spec({ description: "d".repeat(300) }) });
	await page.getByRole("button", { name: "저장", exact: true }).click();
	await expect(page.locator("#rule-form-error li")).toContainText("dddd");
	await expectNoSideScroll(page);

	// 폼을 떠난 뒤에 끊긴 저장과, 끊긴 켜기
	let cut;
	await page.route("**/api/v1/rules/" + id, async (route) => {
		if (route.request().method() !== "PUT") return route.continue();
		if (!cut) await new Promise((resolve) => { cut = resolve; });
		await route.abort();
	});
	await page.getByRole("button", { name: "덮어쓰기" }).click();
	await expect.poll(() => !!cut).toBe(true);
	await page.getByRole("link", { name: "규칙 목록으로" }).click();
	const row = page.locator(`#rules-list li[data-id="${id}"]`);
	await expect(row).toBeVisible();
	cut();
	await expect(page.locator("#app-reports")).toContainText("저장됐는지 알 수 없음");
	await expectNoSideScroll(page);
	// 알림이 떠 있어도 끝까지 내리면 마지막 줄이 가리지 않는다.
	const [last, box] = await page.evaluate(() => {
		scrollTo(0, document.documentElement.scrollHeight);
		return ["#rules-list li:last-child", "#app-reports"].map((selector) => document.querySelector(selector).getBoundingClientRect().toJSON());
	});
	expect(last.bottom).toBeLessThanOrEqual(box.top);
	await row.getByRole("switch").click();
	await expect(page.locator("#rules-error")).toContainText("결과를 받지 못함");
	await expect(row.getByRole("switch")).toHaveText("꺼짐");
	await expectNoSideScroll(page);
	await page.getByRole("button", { name: "알림 닫기" }).click();
	await expect(page.locator("#app-reports")).toBeEmpty();
});

test("규칙을 껐다 켜도 Alert의 관련 검색은 규칙의 검색식을 쓰고, 검색식을 고치면 그룹만 쓴다", async ({ page, request }) => {
	await send(request, 5, { username: "kim" });
	const id = await create(request);
	await request.post(`/api/v1/rules/${id}/run`);
	const { items: [alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
	for (const enabled of [true, false]) {
		expect((await request.put("/api/v1/rules/" + id, { data: spec({ enabled }) })).status()).toBe(200);
	}
	await page.goto("/#/alerts?id=" + alert.id);
	await expect(drawer(page)).toContainText("규칙의 검색식과 그룹으로 찾습니다");

	expect((await request.put("/api/v1/rules/" + id, { data: spec({ query: `source=${source} severity>=1` }) })).status()).toBe(200);
	await page.reload();
	await expect(drawer(page)).toContainText("Alert를 만든 뒤 규칙이 바뀌어 그룹만으로 찾습니다");
});

test("목록을 이어 읽고, 조건은 새로고침과 뒤로 가기에서 남는다", async ({ page, request }) => {
	await send(request, 60, (i) => ({ username: "user" + i }));
	const id = await create(request, { threshold: 1 });
	expect((await (await request.post(`/api/v1/rules/${id}/run`)).json()).detections).toHaveLength(60);
	await page.goto("/#/alerts");
	await page.locator("#alerts-rule").selectOption(id);
	await page.getByLabel("상태").selectOption("open");
	await page.locator("#alerts-range").selectOption("1h");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(page.locator("#alerts-status")).toHaveText(/^앞 50건 표시 · 더 있음/);
	await page.getByRole("button", { name: "더 보기" }).click();
	await expect(page.locator("#alerts-status")).toHaveText(/^Alert 60건/);
	const ids = await page.locator("#alerts-list li").evaluateAll((rows) => rows.map((row) => row.dataset.id));
	expect(new Set(ids).size).toBe(60);
	await page.reload();
	await expect(page.locator("#alerts-status")).toHaveText(/^앞 50건/);
	await expect(page.getByLabel("상태")).toHaveValue("open");
	await expect(page.locator("#alerts-rule")).toHaveValue(id);
	await page.getByLabel("상태").selectOption("closed");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(page.locator("#alerts-status")).toHaveText(/^Alert 0건/);
	await page.goBack();
	await expect(page.getByLabel("상태")).toHaveValue("open");
	await expect(page.locator("#alerts-status")).toHaveText(/^앞 50건/);
});

// PUT은 전체 교체다. 화면이 single_alert를 빼고 보내면 서버가 조용히 끈다. 규칙을 바꾸는 길을 모두 지난 뒤에도 남는지 서버의 값으로 확인한다.
test("규칙에 하나로 만든 규칙은 화면에서 켜고 끄고 고쳐도 단위가 남고, 폼에서 바꾸면 바뀐다", async ({ page, request }) => {
	const short = "e2e " + source.slice(4, 12);
	const saved = async () => (await (await request.get("/api/v1/rules/" + id)).json());
	const id = await create(request, { name: short, single_alert: true });
	await page.goto("/#/rules");
	const row = page.locator(`#rules-list li[data-id="${id}"]`);
	await expect(row.locator("small")).toHaveText(/ · Alert는 규칙에 하나$/);

	// 목록에서 켜고 끈다.
	await row.getByRole("switch").click();
	await expect(notice(page)).toHaveText(/규칙을 켰습니다\.$/);
	expect(await saved()).toMatchObject({ enabled: true, single_alert: true });
	await row.getByRole("switch").click();
	await expect(notice(page)).toHaveText(/규칙을 껐습니다\.$/);
	expect(await saved()).toMatchObject({ enabled: false, single_alert: true });

	// 폼에서 다른 필드를 고치고, 폼에서 켠다.
	await row.getByRole("link").click();
	const one = page.getByRole("radio", { name: /^규칙에 하나/ }), each = page.getByRole("radio", { name: /^그룹마다 하나/ });
	await expect(one).toBeChecked();
	await expect(page.locator("#rule-cooldown_seconds-hint")).toContainText("10분이면 09:00에 만든 Alert는 09:10까지 새 그룹을 받습니다.");
	await page.getByLabel("임계치").fill("6");
	await page.getByRole("button", { name: "저장" }).click();
	await expect(notice(page)).toHaveText("저장했습니다. 규칙은 꺼져 있습니다.");
	expect(await saved()).toMatchObject({ threshold: 6, single_alert: true });
	await page.locator("#rule-state").getByRole("switch").click();
	await expect(notice(page)).toHaveText(/규칙을 켰습니다\.$/);
	expect(await saved()).toMatchObject({ enabled: true, single_alert: true });

	// 그룹 필드를 비운 채로는 서버가 거부한다. 까닭은 이미 보이는 경고 줄이 말하므로 서버의 오류 상자는 만들지 않고, 묶음에 틀렸다고 표시한다.
	await page.getByLabel("그룹 필드").fill("");
	await expect(page.locator("#rule-unit-warning")).toBeVisible();
	await page.getByRole("button", { name: "저장" }).click();
	await expect(page.locator("#rule-form-error")).toContainText("Alert의 단위");
	await expect(page.locator("#rule-unit")).toHaveAttribute("aria-invalid", "true");
	await expect(page.locator("#rule-single_alert-error")).toBeEmpty();
	await expect(page.locator("#rule-unit-warning")).toBeVisible();
	await expect(one).toBeFocused();
	expect(await saved()).toMatchObject({ group_by: "username", single_alert: true });

	// 단위를 바꿔 저장한다. 그룹 필드가 비어 있으면 다시 고를 수 없다.
	await each.check();
	await expect(one).toBeDisabled();
	await page.getByRole("button", { name: "저장" }).click();
	await expect(notice(page)).toHaveText("저장했습니다. 켜진 규칙이라 바로 적용됩니다.");
	expect(await saved()).toMatchObject({ group_by: "", single_alert: false, enabled: true });
	// 그룹 필드의 이름이 길어도 단위의 설명이 화면을 밀어내지 않는다.
	await page.getByLabel("그룹 필드").fill("attributes." + "a".repeat(80));
	for (const width of [1280, 320]) {
		await page.setViewportSize({ width, height: 800 });
		await expectNoSideScroll(page);
	}
});

// 규칙에 하나(single_alert): 실제 서버가 그룹을 Alert 하나에 모으고, 화면이 본 수를 보내 닫는 사이 늘어난 그룹을 놓치지 않는다.
test("규칙에 하나인 규칙의 Alert는 그룹을 모아 보이고, 새 그룹을 알리며, 닫는 사이 그룹이 늘면 닫지 않는다", async ({ page, request }) => {
	const run = async (...users) => {
		for (const username of users) await send(request, 5, { username });
		expect((await request.post(`/api/v1/rules/${id}/run`)).ok(), "지금 실행").toBe(true);
	};
	const id = await create(request, { name: "e2e " + source.slice(4, 12), single_alert: true });
	await run("kim", "lee");
	const row = page.locator("#alerts-list li"), state = page.locator("#alert-state b.alert-status"), keys = page.locator("#alert-groups-list .groups > li:not(.groups-mark) .group-top > .mono");
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.goto("/#/alerts?rule_id=" + id);
	await expect(row).toHaveCount(1);
	await expect(row.locator(".number")).toHaveText("그룹 2개");
	await expect(row.locator(".alert-new")).toBeHidden(); // 아직 아무도 확인하지 않았다.

	// 상세: 그룹 둘. 값은 그 그룹만 찾는 Search 링크이고, 관련 이벤트 검색은 필드 이름(username)을 조건에 더하지 않는다.
	await row.locator("a").click();
	await expect(page.locator("#alert-groups-title")).toHaveText("그룹 · username 2개");
	expect((await keys.allTextContents()).sort()).toEqual(['username="kim"', 'username="lee"']);
	await expect(page.locator("#alert-related a")).toHaveText(`source=${source}`);
	expect(new URLSearchParams((await page.locator("#alert-groups-list a").first().getAttribute("href")).split("?")[1]).get("q")).toMatch(new RegExp(`^source=${source} username="(kim|lee)"$`));
	await drawer(page).getByRole("button", { name: "조사 중으로 변경" }).click();
	await expect(state).toHaveText("조사 중");

	// 조사 중에 그룹이 더해지면 상태는 그대로이고, 목록과 상세가 "새 그룹"으로 알린다.
	await run("park");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(row.locator(".number")).toHaveText("그룹 3개");
	await expect(row.locator(".alert-new")).toHaveText("＋ 새 그룹 1개");
	await expect(drawer(page)).toBeHidden(); // 조회하면 상세가 닫힌다. 다시 연다.
	await row.locator("a").click();
	await expect(page.locator("#alert-groups-title")).toHaveText("그룹 · username 3개 · 새 그룹 1개");
	await expect(page.locator("#alert-groups-list li.new .mono")).toHaveText('username="park"');
	await expect(state).toHaveText("조사 중");
	await page.locator("#alert-confirm").click();
	await expect(page.locator("#alert-groups-title")).toHaveText("그룹 · username 3개");
	await expect(row.locator(".alert-new")).toBeHidden();

	// 화면이 셋을 본 채로 넷째가 더해진다. 닫기는 막히고 더해진 그룹이 그 자리에 보인다. 다시 누르면 닫힌다.
	await run("choi");
	await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
	const box = page.locator("#alert-state .alert-grown");
	await expect(box).toContainText("닫지 않았습니다. 그 뒤 그룹 1개가 더해졌습니다 (3개 → 4개)");
	await expect(box.locator("li .mono")).toHaveText('username="choi"');
	await expect(box).toBeFocused();
	await expect(state).toHaveText("조사 중");
	await expect(page.locator("#alert-groups-title")).toHaveText("그룹 · username 4개 · 새 그룹 1개");
	await expect(row.locator(".number")).toHaveText("그룹 4개");
	await drawer(page).getByRole("button", { name: "닫힘으로 변경" }).click();
	await expect(state).toHaveText("닫힘");
	await expect(box).toBeHidden();
	expect((await (await request.get("/api/v1/alerts?rule_id=" + id)).json()).items).toMatchObject([{ status: "closed", group_count: 4, confirmed_group_count: 4 }]);

	// 그룹으로 찾으면 묶음 Alert가 나오고 그 그룹으로 좁혀져 열린다. 값만 적으면 0건이 아니라 입력란의 오류다.
	await page.getByRole("button", { name: "상세 닫기" }).click();
	await page.getByLabel("그룹", { exact: true }).fill("username=park");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(page.locator("#alerts-status")).toContainText('· 그룹 username="park" ·');
	await expect(row.locator(".alert-match")).toHaveText('username="park" 포함');
	await row.locator("a").click();
	await expect(keys).toHaveText(['username="park"']);
	await page.getByRole("button", { name: "상세 닫기" }).click();
	await page.getByLabel("그룹", { exact: true }).fill("park");
	await page.getByRole("button", { name: "조회" }).click();
	await expect(page.locator("#alerts-group-error")).toContainText("그룹: 조회하지 않았습니다");
	await expect(row).toHaveCount(1); // 앞의 목록이 남는다.
	await expect(page.locator("#alerts-status")).toContainText('· 그룹 username="park" ·'); // 상태 글과 주소도 앞의 조회 그대로다.
	expect(new URL(page.url()).hash).toContain("group=username%3Dpark");
	await expectNoSideScroll(page);
});
