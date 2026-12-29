const { randomUUID } = require("node:crypto");
const { test, expect } = require("@playwright/test");

// 로그인, 세션의 끝, 사용자 교체. 다음 사용자는 화면만 알면 되므로 로그인과 /me의 응답을 대신한다.
const { MINISIEM_USER: username, MINISIEM_PASSWORD: password, MINISIEM_INGEST_TOKEN: token } = process.env;
const dialog = (page) => page.getByRole("dialog", { name: "MiniSIEM 로그인" });

async function login(page, name = username) {
	await dialog(page).getByLabel("아이디").fill(name);
	await dialog(page).getByLabel("비밀번호").fill(password);
	await dialog(page).getByLabel("비밀번호").press("Enter");
}

// 이벤트와 규칙으로 Alert 하나를 만든다. 규칙의 이름은 "e2e "로 시작해야 CI가 그 Alert를 지운다.
async function raiseAlert(request) {
	const source = "e2e-" + randomUUID();
	const event = { timestamp: new Date(Date.now() - 20 * 1000).toISOString(), source_type: "application", source, severity: 2, message: "e2e login" };
	const sent = await request.post("/api/v1/events", { headers: { Authorization: "Bearer " + token }, data: event });
	expect(sent.status()).toBe(200);
	const created = await request.post("/api/v1/rules", { data: { name: "e2e login " + source, description: "", enabled: false, query: "source=" + source,
		window_seconds: 600, threshold: 1, group_by: "", severity: 4, cooldown_seconds: 600, schedule_seconds: 60 } });
	const { id } = await created.json();
	await request.post(`/api/v1/rules/${id}/run`);
	const { items: [alert] } = await (await request.get("/api/v1/alerts?rule_id=" + id)).json();
	await request.delete("/api/v1/rules/" + id);
	return alert.id;
}

for (const [device, viewport] of Object.entries({ desktop: { width: 1280, height: 800 }, mobile: { width: 375, height: 667 } })) {
	test.describe(device, () => {
		test.use({ viewport, storageState: { cookies: [], origins: [] } });

		test("로그인하면 열려던 주소로 가고, 로그아웃하면 서버의 세션도 끝난다", async ({ page, context }) => {
			await page.goto("/#/search?q=severity%3E%3D4&range=1h");
			await expect(dialog(page)).toBeVisible();
			await expect(dialog(page).getByLabel("아이디")).toBeFocused();
			await expect(page.locator("#app-root")).toBeEmpty();
			await page.keyboard.press("Escape");
			await page.keyboard.press("Escape"); // Chrome은 두 번째 Escape를 막지 못하게 한다.
			await expect(dialog(page)).toBeVisible();
			await dialog(page).getByLabel("아이디").fill(username);
			await dialog(page).getByLabel("비밀번호").fill("틀린 비밀번호입니다. 아주 깁니다.");
			await dialog(page).getByRole("button", { name: "로그인" }).click();
			await expect(dialog(page).getByRole("alert")).toContainText("로그인하지 못함");
			await expect(dialog(page).getByLabel("비밀번호")).toBeFocused();
			await expect(dialog(page).getByLabel("비밀번호")).toHaveValue("");
			expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

			await login(page);
			await expect(dialog(page)).toBeHidden();
			await expect(page.locator("#search-status")).toHaveText(/^이벤트 [\d,]+건/);
			await expect(page.getByLabel("검색식")).toHaveValue("severity>=4");
			await expect(page.locator("#user-name")).toHaveText(username);
			expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

			const [cookie] = await context.cookies();
			expect(cookie).toMatchObject({ httpOnly: true, sameSite: "Strict" });
			expect(await page.evaluate((value) => JSON.stringify(localStorage).includes(value) || document.cookie !== "", cookie.value)).toBe(false);
			const other = await context.newPage(); // 같은 사용자의 다른 탭
			await other.goto("/#/rules");
			await expect(other.locator("#rules-status")).toHaveText(/^규칙 \d+개/);

			await page.getByRole("button", { name: "로그아웃" }).click();
			for (const tab of [page, other]) {
				await expect(dialog(tab)).toBeVisible();
				await expect(tab).toHaveURL(/#\/overview$/);
				await expect(tab.locator("#app-root")).toBeEmpty();
			}
			expect(await context.cookies()).toEqual([]);
			await context.addCookies([cookie]); // 앞의 쿠키를 가지고 있어도 쓸 수 없다.
			expect((await context.request.get("/api/v1/rules")).status()).toBe(401);
		});
	});
}

test("세션이 끝나도 보던 주소와 쓰던 메모에서 이어진다", async ({ page, context, request }) => {
	const id = await raiseAlert(request);
	await page.goto("/#/alerts?status=open&id=" + id);
	const note = page.getByLabel("새 메모");
	await note.fill("쓰던 메모");
	await context.clearCookies();
	await page.getByRole("button", { name: "메모 저장" }).click();
	await expect(dialog(page)).toBeVisible();
	await expect(dialog(page).getByLabel("아이디")).toHaveValue(username);
	await expect(dialog(page).getByLabel("비밀번호")).toBeFocused();
	await login(page);
	await expect(dialog(page)).toBeHidden();
	await expect(page).toHaveURL(new RegExp(`#/alerts\\?status=open&id=${id}$`));
	await expect(note).toHaveValue("쓰던 메모");
	await expect(page.locator("#alert-notes li")).toHaveCount(0);
	await page.getByRole("button", { name: "메모 저장" }).click();
	await expect(page.locator("#alert-notes li")).toHaveCount(1);
});

test("세션이 끝난 뒤 같은 사용자면 담당자 입력과 줄의 표시가 남고, 다른 사용자면 묻지 않고 넘어가 아무것도 남지 않는다", async ({ page, context, request }) => {
	const id = await raiseAlert(request);
	const path = "/#/alerts?id=" + id;
	const asked = []; // 떠나기 전에 브라우저가 물은 횟수
	page.on("dialog", (shown) => { asked.push(shown.type()); shown.accept(); });
	const note = page.getByLabel("새 메모"), input = page.getByLabel("담당자", { exact: true });
	const marks = page.locator(`#alerts-list li[data-id="${id}"] .alert-draft`).filter({ visible: true });
	const expire = async () => {
		await context.clearCookies();
		await page.evaluate(() => { MiniSIEM.api.request("GET", "/me").catch(() => {}); });
		await expect(dialog(page)).toBeVisible();
	};

	await page.goto(path);
	await note.fill("쓰던 메모");
	await input.fill("고치던 이름");
	await expect(marks).toHaveText(["저장하지 않은 메모 있음", "저장하지 않은 담당자 입력 있음"]);

	// 같은 사용자: 보던 화면과 쓰던 글에서 이어진다.
	await expire();
	await login(page);
	await expect(dialog(page)).toBeHidden();
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await expect(note).toHaveValue("쓰던 메모");
	await expect(input).toHaveValue("고치던 이름");
	await expect(page.locator("#alert-assigned")).toHaveText("(없음)");
	await expect(marks).toHaveCount(2);
	expect(asked).toEqual([]);

	// 다른 사용자: 페이지를 새로 읽는다. 앞 사용자의 글 때문에 새 사용자가 확인 창을 보지 않는다.
	await expire();
	await context.route("**/api/v1/login", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/me", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/dashboard/summary?*", (route) => route.fulfill({ status: 503, json: { code: "search_failed", message: "m", details: null, request_id: "r" } }));
	await login(page, "next-user");
	await expect(page.locator("#user-name")).toHaveText("next-user");
	await expect(page).toHaveURL(/#\/overview$/);
	expect(asked, "사용자가 바뀔 때는 묻지 않는다").toEqual([]);
	expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain("쓰던 메모");
	expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain("고치던 이름");

	await context.addCookies((await request.storageState()).cookies); // 다음 사용자의 세션
	await page.goto(path);
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await expect(note).toHaveValue("");
	await expect(input).toHaveValue("");
	await expect(marks).toHaveCount(0);
	expect(await page.content()).not.toContain("고치던 이름");
	await page.reload();
	expect(asked, "새 사용자에게는 쓴 글이 없다").toEqual([]);
});

test("로그인 창이 떠 있는 동안 폭이 1280px을 넘나들면 옆 상세를 닫고 그 위에 다시 열지 않으며, 쓰던 글은 남는다", async ({ page, context, request }) => {
	const id = await raiseAlert(request);
	const drawer = page.locator("#alert-drawer");
	const note = page.getByLabel("새 메모"), input = page.getByLabel("담당자", { exact: true });
	const marks = page.locator(`#alerts-list li[data-id="${id}"] .alert-draft`).filter({ visible: true });
	const modals = () => page.evaluate(() => Array.from(document.querySelectorAll("dialog:modal")).map((el) => el.id));
	const expire = async () => {
		await context.clearCookies();
		await page.evaluate(() => { MiniSIEM.api.request("GET", "/me").catch(() => {}); });
		await expect(dialog(page)).toBeVisible();
	};
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.goto("/#/alerts?id=" + id);
	await note.fill("쓰던 메모");
	await input.fill("고치던 이름");

	// 폭이 그대로면 상세를 닫지 않는다. 같은 사용자가 로그인하면 보던 Alert에서 이어진다.
	await expire();
	expect(await modals()).toEqual(["login-dialog"]);
	expect(await drawer.evaluate((el) => el.open)).toBe(true);
	await login(page);
	await expect(dialog(page)).toBeHidden();
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await expect(note).toHaveValue("쓰던 메모");
	await expect(input).toHaveValue("고치던 이름");

	// 로그인 창이 떠 있을 때 폭이 줄면 모달로 다시 열지 않고 닫는다. 주소에서도 빠진다.
	await expire();
	const entries = await page.evaluate(() => history.length);
	// 상세가 한 번이라도 다시 열리면 적는다. 닫히기 전에 로그인 창 위에 놓이는 순간도 없어야 한다.
	await drawer.evaluate((el) => {
		window.reopened = [];
		for (const name of ["show", "showModal"]) el[name] = function () { window.reopened.push(name); return HTMLDialogElement.prototype[name].call(this); };
	});
	const reopened = () => page.evaluate(() => window.reopened);
	await page.setViewportSize({ width: 1100, height: 800 });
	await expect.poll(() => drawer.evaluate((el) => el.open)).toBe(false); // 폭이 바뀐 것은 브라우저가 조금 뒤에 알린다.
	expect(await reopened()).toEqual([]);
	expect(await modals()).toEqual(["login-dialog"]);
	await expect(page).not.toHaveURL(/id=/);
	expect(await page.evaluate(() => history.length)).toBe(entries);
	await expect(dialog(page).getByLabel("비밀번호")).toBeFocused();
	// 그동안 뒤로 가기로 id가 든 주소가 와도 로그인 창 위에 열지 않는다.
	await page.evaluate((hash) => { location.hash = hash; }, "#/alerts?id=" + id);
	await page.evaluate(() => { location.hash = "#/alerts"; });
	await page.setViewportSize({ width: 1280, height: 800 });
	await expect.poll(() => page.evaluate(() => matchMedia("(min-width: 1280px)").matches)).toBe(true);
	await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => setTimeout(resolve, 100)))); // 폭이 바뀐 것을 화면이 들은 뒤
	expect(await drawer.evaluate((el) => el.open)).toBe(false);
	expect(await modals()).toEqual(["login-dialog"]);

	await login(page);
	await expect(dialog(page)).toBeHidden();
	await expect(drawer).toBeHidden();
	expect(await reopened(), "로그인하기 전에도 뒤에도 다시 열지 않았다").toEqual([]);
	await expect(marks).toHaveText(["저장하지 않은 메모 있음", "저장하지 않은 담당자 입력 있음"]);
	await page.locator(`#alerts-list li[data-id="${id}"] a`).click();
	await expect(note).toHaveValue("쓰던 메모");
	await expect(input).toHaveValue("고치던 이름");
});

test("로그인 창은 앞 화면을 가리고, 오류가 나타나도 아이디 입력란이 제자리이며, 낮은 창에서도 버튼이 보인다", async ({ page, context }) => {
	await page.setViewportSize({ width: 1280, height: 600 });
	await page.goto("/#/search?q=" + encodeURIComponent("source=secret-query") + "&range=1h");
	const query = page.locator("#search-q");
	await expect(query).toHaveValue("source=secret-query");
	await context.clearCookies();
	await page.locator("#search-form").evaluate((form) => form.requestSubmit());
	await expect(dialog(page)).toBeVisible();

	for (const media of [{ colorScheme: "light" }, { colorScheme: "dark" }, { colorScheme: "dark", forcedColors: "active" }]) {
		await page.emulateMedia(media);
		// 가림막은 불투명하고 화면 전체를 덮는다. 검색식이 있던 자리도 로그인 창의 것이다.
		const covered = await page.evaluate(() => {
			const login = document.querySelector("#login-dialog"), back = getComputedStyle(login, "::backdrop").backgroundColor;
			const box = document.querySelector("#search-q").getBoundingClientRect();
			const points = [[2, 2], [innerWidth - 2, 2], [2, innerHeight - 2], [innerWidth - 2, innerHeight - 2], [box.left + 5, box.top + 5]];
			return { back, top: points.every(([x, y]) => document.elementFromPoint(x, y) === login), modals: [...document.querySelectorAll("dialog:modal")].map((el) => el.id) };
		});
		expect(covered.back, JSON.stringify(media)).toMatch(/^rgb\(/); // rgba나 transparent가 아니다.
		expect(covered.top, JSON.stringify(media)).toBe(true);
		expect(covered.modals.at(-1)).toBe("login-dialog");
	}
	await page.emulateMedia({ colorScheme: "light", forcedColors: "none" });

	// 오류가 나타나도 창은 아래로만 커진다. 서버의 시도 제한을 건드리지 않게 응답을 대신한다.
	const name = dialog(page).getByLabel("아이디"), button = dialog(page).getByRole("button");
	const before = await name.boundingBox();
	await page.route("**/api/v1/login", (route) => route.fulfill({ status: 429, headers: { "Retry-After": "57" }, contentType: "application/json",
		body: JSON.stringify({ code: "too_many_attempts", message: "로그인에 여러 번 실패했습니다. 57초 뒤에 다시 시도하세요.", details: null, request_id: "e2e" }) }), { times: 1 });
	await dialog(page).getByLabel("비밀번호").fill("wrong");
	await dialog(page).getByLabel("비밀번호").press("Enter");
	await expect(page.locator("#login-error")).toContainText("로그인하지 못함");
	await expect(page.locator("#login-error")).toContainText("로그인에 여러 번 실패했습니다. 57초 뒤에");
	const after = await name.boundingBox();
	expect(Math.abs(after.y - before.y)).toBeLessThanOrEqual(1);
	expect(Math.abs(after.x - before.x)).toBeLessThanOrEqual(1);
	await expect(button).toBeInViewport({ ratio: 1 });
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

	// 낮은 창에서도 창이 화면 안에 있고 버튼에 닿는다.
	await page.setViewportSize({ width: 1280, height: 400 });
	expect((await dialog(page).boundingBox()).y + (await dialog(page).boundingBox()).height, "창 아래").toBeLessThanOrEqual(400);
	await button.focus();
	await expect(button).toBeInViewport({ ratio: 1 });
	expect(await button.evaluate((el) => { const box = el.getBoundingClientRect(), outer = el.closest("dialog").getBoundingClientRect(); return box.top >= outer.top && box.bottom <= outer.bottom; }), "버튼이 창 안에서 보인다").toBe(true);
	await page.setViewportSize({ width: 1280, height: 600 });
	expect(Math.abs((await name.boundingBox()).y - before.y), "돌아온 뒤 아이디 입력란").toBeLessThanOrEqual(1);

	// 확인하는 중: 눌리지 않는 모양이고 focus는 남는다.
	let release;
	await page.route("**/api/v1/login", async (route) => { await new Promise((resolve) => { release = resolve; }); await route.continue(); }, { times: 1 });
	await dialog(page).getByLabel("비밀번호").fill(password);
	await button.focus();
	await page.keyboard.press("Enter");
	await expect(button).toHaveText("확인하는 중…");
	await expect(button).toHaveAttribute("aria-disabled", "true");
	await expect(button).toBeFocused();
	await expect(button).toHaveCSS("background-color", "rgba(0, 0, 0, 0)"); // 배경이 80ms 동안 바뀐다.
	expect(Math.abs((await name.boundingBox()).y - before.y)).toBeLessThanOrEqual(1);
	await expect.poll(() => typeof release).toBe("function");
	release();
	await expect(dialog(page)).toBeHidden();
	await expect(query).toHaveValue("source=secret-query");
});

test("로그인을 묻는 동안 주소가 바뀌면 로그인한 뒤에 그 주소로 가고 초안은 남는다", async ({ page, context, request }) => {
	const [first, second] = [await raiseAlert(request), await raiseAlert(request)];
	const go = (hash) => page.evaluate((next) => { location.hash = next; }, hash);
	await page.goto("/#/alerts?id=" + first);
	const note = page.getByLabel("새 메모");
	await note.fill("쓰던 메모");
	await go("#/rules?id=new"); // 열린 dialog가 없는 화면이다.
	await page.getByLabel("이름").fill("쓰던 규칙");
	await context.clearCookies();
	await page.getByRole("button", { name: "저장" }).click();
	await expect(dialog(page)).toBeVisible();

	await go("#/alerts?id=" + second);
	await page.keyboard.press("Escape");
	await page.keyboard.press("Escape");
	await expect(page).toHaveURL(new RegExp(`#/alerts\\?id=${second}$`));
	await login(page); // 다른 dialog에 덮였으면 입력할 수 없다.
	await expect(dialog(page)).toBeHidden();
	await expect(page).toHaveURL(new RegExp(`#/alerts\\?id=${second}$`));
	await expect(page.locator("#alert-state b")).toHaveText("열림");
	await expect(note).toHaveValue("");

	await go("#/alerts?id=" + first);
	await expect(note).toHaveValue("쓰던 메모");
	await go("#/rules?id=new");
	await expect(page.getByLabel("이름")).toHaveValue("쓰던 규칙");
});

test("다른 사용자가 로그인하면 앞 사용자의 초안, 결과, 저장 중이던 요청이 남지 않는다", async ({ page, context, request }) => {
	const id = await raiseAlert(request);
	const path = "/#/alerts?id=" + id;
	const other = await context.newPage(); // 앞 사용자가 열어 둔 다른 탭
	for (const tab of [page, other]) {
		await tab.goto(path);
		await tab.getByLabel("새 메모").fill("앞 사용자의 메모");
	}
	// 다른 탭에서는 메모를 저장하는 중이다. 요청은 서버에 닿기 전에 멈춰 있다.
	let release;
	const held = new Promise((resolve) => { release = resolve; });
	const saving = other.waitForRequest("**/notes");
	await other.route("**/notes", async (route) => {
		await held;
		await route.fulfill({ status: 201, json: { body: "앞 사용자의 메모", created_at: new Date().toISOString() } }).catch(() => {}); // 떠난 화면의 요청이다.
	});
	await other.getByRole("button", { name: "메모 저장" }).click();
	await saving;

	await context.clearCookies();
	await page.getByRole("button", { name: "메모 저장" }).click();
	await expect(dialog(page)).toBeVisible();
	await context.route("**/api/v1/login", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/me", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/dashboard/summary?*", (route) => route.fulfill({ status: 503, json: { code: "search_failed", message: "m", details: null, request_id: "r" } }));
	await login(page, "next-user");
	for (const tab of [page, other]) {
		await expect(tab.locator("#user-name")).toHaveText("next-user");
		await expect(tab).toHaveURL(/#\/overview$/);
	}
	release();
	for (const tab of [page, other]) {
		await tab.unroute("**/notes");
		await context.addCookies((await request.storageState()).cookies); // 다음 사용자의 세션
		await tab.goto(path);
		await expect(tab.locator("#alert-state b")).toHaveText("열림");
		await expect(tab.getByLabel("새 메모")).toHaveValue("");
		await expect(tab.locator("#alert-notes li")).toHaveCount(0);
		await expect(tab.locator("#app-reports")).toBeEmpty();
	}
});

test("다른 탭의 알림을 받지 못해도 앞 사용자의 요청을 보내지 않고 늦은 응답을 보이지 않는다", async ({ page, request }) => {
	const id = await raiseAlert(request);
	const change = () => page.evaluate(() => localStorage.setItem("minisiem.user", "next-user")); // 바꾼 탭 자신에게는 storage 이벤트가 오지 않는다.
	const notes = [];
	let release;
	await page.route("**/notes", async (route) => {
		notes.push(route.request().postDataJSON().body);
		await new Promise((resolve) => { release = resolve; });
		await route.fulfill({ status: 201, json: { body: "늦은 응답", created_at: new Date().toISOString() } });
	});
	await page.goto("/#/alerts?id=" + id);
	await page.getByLabel("새 메모").fill("먼저 보낸 메모");
	await page.getByRole("button", { name: "메모 저장" }).click();
	await expect.poll(() => notes.length).toBe(1);
	await change();
	release();
	await expect(page).toHaveURL(/#\/overview$/);
	await expect(page.locator("#user-name")).toHaveText(username); // 새로 불러온 화면이 지금의 쿠키를 다시 확인했다.

	await page.goto("/#/alerts?id=" + id);
	await page.getByLabel("새 메모").fill("보내지 않을 메모");
	// 바꾼 뒤 누르기 전에 화면이 스스로 보낸 요청이 먼저 새로 불러오면 누를 단추가 없다.
	await page.getByRole("button", { name: "메모 저장" }).evaluate((button) => {
		localStorage.setItem("minisiem.user", "next-user");
		button.click();
	});
	await expect(page).toHaveURL(/#\/overview$/);
	expect(notes).toEqual(["먼저 보낸 메모"]);
});

test("고치던 규칙이 있으면 새로고침할 때 묻고, 다른 사용자로 넘어갈 때는 묻지 않는다", async ({ page, context }) => {
	const asked = []; // 떠나기 전에 브라우저가 물은 횟수
	page.on("dialog", (shown) => { asked.push(shown.type()); shown.accept(); });
	const input = page.locator("#rule-name");
	await page.goto("/#/rules?id=new");
	await page.reload();
	expect(asked, "고친 것이 없으면 묻지 않는다").toEqual([]);
	await input.fill("쓰던 규칙");
	await page.reload();
	await expect(input).toHaveValue("");
	expect(asked).toEqual(["beforeunload"]);

	await input.fill("쓰던 규칙");
	await context.clearCookies();
	await page.evaluate(() => { MiniSIEM.api.request("GET", "/me").catch(() => {}); });
	await expect(dialog(page)).toBeVisible();
	await context.route("**/api/v1/login", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/me", (route) => route.fulfill({ json: { username: "next-user" } }));
	await context.route("**/api/v1/dashboard/summary?*", (route) => route.fulfill({ status: 503, json: { code: "search_failed", message: "m", details: null, request_id: "r" } }));
	await login(page, "next-user");
	await expect(page.locator("#user-name")).toHaveText("next-user");
	await expect(page).toHaveURL(/#\/overview$/);
	expect(asked, "사용자가 바뀔 때는 묻지 않는다").toEqual(["beforeunload"]);
});
