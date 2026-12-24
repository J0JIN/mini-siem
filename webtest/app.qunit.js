QUnit.module("app.js 시작", function () {
	QUnit.test("상태를 확인하고 기본 화면을 연다", async function (assert) {
		// 기본 화면으로 옮기는 hashchange는 스크립트를 모두 불러온 뒤에 온다.
		while (network.count() < 2) await new Promise(function (resolve) { setTimeout(resolve); });
		assert.equal(location.hash, "#/overview");
		const health = network.take();
		assert.equal(health.name, "GET /api/v1/health");
		await health.reply(200, { status: "ok" });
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
	});

	QUnit.test.each("503이면 준비되지 않은 DB만 표시", {
		clickhouse: [{ clickhouse: "unavailable", postgres: "ok" }, "DB 준비 안 됨: clickhouse"],
		postgres: [{ clickhouse: "ok", postgres: "unavailable" }, "DB 준비 안 됨: postgres"],
		"둘 다": [{ clickhouse: "unavailable", postgres: "unavailable" }, "DB 준비 안 됨: clickhouse, postgres"],
	}, async function (assert, [dbs, want]) {
		const body = { status: "degraded", components: { api: "ok", ...dbs }, code: "database_unavailable" };
		assert.equal(await statusFor(assert, 503, body), want);
	});

	QUnit.test("API 응답 없음", async function (assert) {
		assert.equal(await statusFor(assert, 0, ""), "API 응답 없음");
	});

	QUnit.test.each("components가 없는 오류", {
		JSON: [500, { code: "internal_error", message: "오류", details: null, request_id: "r" }],
		HTML: [502, "<h1>Bad Gateway</h1>"],
	}, async function (assert, [status, body]) {
		assert.equal(await statusFor(assert, status, body), "상태 확인 실패");
	});
});

QUnit.module("app.js 탐색", function () {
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
