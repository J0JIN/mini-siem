QUnit.module("app.js 시작", function () {
	QUnit.test("로그인한 사용자를 확인한 뒤에 기본 화면을 연다", async function (assert) {
		const health = network.take();
		assert.equal(health.name, "GET /api/v1/health");
		await health.reply(200, { status: "ok" });
		const me = network.take();
		assert.equal(me.name, "GET /api/v1/me");
		assert.equal(network.count(), 0);
		await me.reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
		assert.true($("#login-dialog")[0].open);
		assert.equal($("#app-root").text(), "");

		$("#login-username").val("kim");
		$("#login-password").val("wrong");
		$("#login-form").trigger("submit").trigger("submit"); // 두 번 눌러도 한 번 보낸다.
		let login = network.take();
		assert.equal(network.count(), 0);
		assert.equal(login.name, "POST /api/v1/login");
		assert.deepEqual(login.body, { username: "kim", password: "wrong" });
		await login.reply(401, { code: "invalid_credentials", message: "아이디나 비밀번호가 틀렸습니다.", details: null, request_id: "r" });
		assert.true($("#login-error").text().includes("아이디나 비밀번호가 틀렸습니다."));
		assert.equal($("#login-password").val(), "");
		$("#login-form").trigger("submit");
		await network.take().reply(429, { code: "too_many_attempts", message: "m", details: null, request_id: "r" }, "Retry-After: 60");
		assert.true($("#login-error").text().includes("로그인에 여러 번 실패했습니다. 60초 뒤에"));

		$("#login-form").trigger("submit");
		login = network.take();
		await login.reply(200, { username: "kim" });
		assert.false($("#login-dialog")[0].open);
		assert.equal($("#login-error").text() + $("#login-password").val(), "");
		assert.equal($("#user-name").text(), "kim");
		// 기본 화면으로 옮기는 hashchange를 기다린다.
		while (!network.count()) await new Promise(function (resolve) { setTimeout(resolve); });
		assert.equal(location.hash, "#/overview");
		const overview = network.take();
		assert.true(overview.name.startsWith("GET /api/v1/dashboard/summary?"));
		await visit("#/blank");
		assert.true(overview.aborted);
		const header = network.take(); // 상단에는 아직 값이 없으므로 다시 읽는다.
		assert.true(header.name.startsWith("GET /api/v1/dashboard/summary?"));
		await header.reply(503, {});
		assert.equal($("#ingest-status").text(), "확인 못 함");
		assert.equal($("#open-alerts").text(), "열린 Alert 확인 못 함");
	});
});

QUnit.module("login.js 세션이 끝났을 때", function () {
	const expired = { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" };
	const failed = function (path) { return MiniSIEM.api.request("GET", path).catch(function (error) { return error; }); };

	QUnit.test("한 번만 묻고, 다시 로그인하면 보던 화면에서 이어진다", async function (assert) {
		const calls = [];
		MiniSIEM.views.blank = { open: function () { calls.push("open"); }, update: function (params) { calls.push(params.get("a")); }, close: function () {} };
		await visit("#/overview");
		await network.take().reply(503, {});
		await visit("#/blank?a=1");
		const waiting = [failed("/x"), failed("/y"), failed("/late")];
		await network.take().reply(401, expired);
		await network.take().reply(401, expired);
		const late = network.take();
		assert.true($("#login-dialog")[0].open);
		assert.equal($("#login-username").val(), "kim");
		assert.true($("#login-note").text().includes("보던 화면에서 이어집니다"));
		await visit("#/overview"); // 묻는 동안 바뀐 주소로는 로그인한 뒤에 간다.
		await visit("#/blank?a=2");
		assert.deepEqual(calls, ["open", "1"]);
		assert.equal(network.count(), 0);
		$("#login-password").val("right");
		$("#login-form").trigger("submit");
		await network.take().reply(200, { username: "kim" });
		assert.false($("#login-dialog")[0].open);
		assert.deepEqual(calls, ["open", "1", "2"]);
		await network.take().reply(503, {}); // 상단의 요약
		await late.reply(401, expired); // 다시 로그인하기 전에 보낸 요청이다.
		assert.false($("#login-dialog")[0].open);
		assert.deepEqual((await Promise.all(waiting)).map(function (error) { return error.status; }), [401, 401, 401]);
		delete MiniSIEM.views.blank;
		await visit("#/overview");
		await network.take().reply(503, {});
		await visit("#/blank");
	});
});

QUnit.module("app.js health 표시", function () {
	async function statusFor(assert, status, body) {
		const checked = MiniSIEM.checkHealth();
		const request = network.take();
		assert.equal(request.name, "GET /api/v1/health");
		request.reply(status, body);
		await checked;
		return $("#health-status").text();
	}

	QUnit.test("정상", async function (assert) {
		const body = { status: "ok", components: { api: "ok", clickhouse: "ok", postgres: "ok" } };
		assert.equal(await statusFor(assert, 200, body), "정상");
		assert.equal($("#health-status")[0].className, "state state-ok");
	});

	QUnit.test.each("503이면 준비되지 않은 DB만 표시", {
		clickhouse: [{ clickhouse: "unavailable", postgres: "ok" }, "DB 준비 안 됨: clickhouse"],
		postgres: [{ clickhouse: "ok", postgres: "unavailable" }, "DB 준비 안 됨: postgres"],
		"둘 다": [{ clickhouse: "unavailable", postgres: "unavailable" }, "DB 준비 안 됨: clickhouse, postgres"],
	}, async function (assert, [dbs, want]) {
		const body = { status: "degraded", components: { api: "ok", ...dbs }, code: "database_unavailable" };
		assert.equal(await statusFor(assert, 503, body), want);
		assert.equal($("#health-status")[0].className, "state state-warning");
	});

	QUnit.test("API 응답 없음", async function (assert) {
		assert.equal(await statusFor(assert, 0, ""), "API 응답 없음");
		assert.equal($("#health-status")[0].className, "state state-warning");
	});

	QUnit.test.each("components가 없는 오류", {
		JSON: [500, { code: "internal_error", message: "오류", details: null, request_id: "r" }],
		HTML: [502, "<h1>Bad Gateway</h1>"],
	}, async function (assert, [status, body]) {
		assert.equal(await statusFor(assert, status, body), "상태 확인 실패");
	});
});

QUnit.module("app.js 탐색", function () {
	QUnit.test("머리글의 높이를 --header에 넣는다", async function (assert) {
		const $header = $(".app-header").css("height", "77px");
		const frame = function () { return new Promise(requestAnimationFrame); };
		await frame();
		await frame();
		assert.equal(document.documentElement.style.getPropertyValue("--header"), "77px");
		$header.removeAttr("style");
	});

	QUnit.test("없는 화면은 준비 중으로, 모르는 주소는 기본 화면으로 간다", async function (assert) {
		await visit("#/overview");
		await network.take().reply(503, {});
		await visit("#/blank");
		assert.equal($("#app-root").text(), "Blank 화면은 준비 중입니다.");
		assert.equal($("#app-nav a[aria-current]").text(), "Blank");
		await visit("#/constructor");
		await hashChanged();
		assert.equal(location.hash, "#/overview");
		assert.equal($("#app-nav a[aria-current]").text(), "Overview");
		await network.take().reply(503, {});
		await visit("#/blank");
	});

	QUnit.test("화면은 들어올 때 한 번 열리고, 주소가 바뀔 때마다 조건을 받고, 떠날 때 닫힌다", async function (assert) {
		const calls = [];
		await visit("#/overview");
		await network.take().reply(503, {});
		MiniSIEM.views.blank = {
			open: function ($root) { calls.push("open " + $root.children().length); $root.append("<p>"); },
			update: function (params) { calls.push("update " + params.get("status")); },
			close: function () { calls.push("close " + $("#app-root").children().length); },
		};
		await visit("#/blank?status=open");
		await visit("#/blank?status=closed");
		MiniSIEM.go("blank", { status: "closed" }); // 같은 주소로 가도 다시 조회한다.
		await visit("#/overview");
		delete MiniSIEM.views.blank;
		await network.take().reply(503, {});
		await visit("#/blank");
		assert.deepEqual(calls, ["open 0", "update open", "update closed", "update closed", "close 1"]);
	});
});

QUnit.module("api.js 오류", function () {
	const json = { code: "search_failed", message: "서버의 문구", details: { a: 1 }, request_id: "r-1" };
	QUnit.test.each("종류마다 다르게 알린다", {
		"연결 끊김": [0, "", "", "연결 끊김", /API가 켜져 있는지/],
		"429": [429, { ...json, code: "too_many_requests" }, "Retry-After: 7", "요청이 몰림", /7초 뒤에 다시/],
		"503": [503, json, "", "서버가 처리하지 못함", /^서버의 문구$/],
		HTML: [502, "<h1>Bad Gateway</h1>", "", "오류 (HTTP 502)", /해석하지 못했습니다/],
		"깨진 200": [200, "{", "", "오류 (HTTP 200)", /해석하지 못했습니다/],
	}, async function (assert, [status, body, headers, title, message]) {
		const failed = MiniSIEM.api.request("GET", "/x").then(function () { assert.true(false, "성공함"); }, function (error) { return error; });
		network.take().reply(status, body, headers);
		const error = await failed;
		assert.equal(error.title, title);
		assert.true(message.test(error.message), error.message);
		if (body.code) assert.deepEqual([error.code, error.details, error.requestId], [body.code, { a: 1 }, "r-1"]);
	});

	QUnit.test("시간 초과는 연결 끊김과 구분한다", async function (assert) {
		await assert.rejects(MiniSIEM.api.request("GET", "/x", { timeout: 1 }), function (error) {
			return error.title === "응답 시간 초과" && error.code === "timeout";
		});
		assert.true(network.take().aborted);
	});

	QUnit.test("이미 취소한 요청은 보내지 않은 것과 같다", async function (assert) {
		const controller = new AbortController();
		controller.abort();
		await assert.rejects(MiniSIEM.api.request("GET", "/x", { signal: controller.signal }));
		assert.true(network.take().aborted);
	});
});
