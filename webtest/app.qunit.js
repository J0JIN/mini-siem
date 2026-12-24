QUnit.module("app.js health 표시", function () {
	let reply;
	let requested;

	// 네트워크만 대신하고 응답 해석은 실제 jQuery에 맡긴다.
	$.ajaxTransport("json", function (options) {
		return {
			send: function (headers, complete) {
				requested = options.type + " " + options.url;
				complete(reply.status, reply.status ? "" : "error", { text: reply.body });
			},
			abort: function () {},
		};
	});

	// app.js는 불러올 때 한 번 실행되므로 테스트마다 다시 불러온다.
	async function statusFor(status, body) {
		reply = { status: status, body: typeof body === "string" ? body : JSON.stringify(body) };
		requested = "";
		await new Promise(function (resolve, reject) {
			const script = document.createElement("script");
			script.src = "../web/assets/js/app.js";
			script.onload = resolve;
			script.onerror = reject;
			document.body.append(script);
		});
		// app.js가 등록한 ready 콜백 다음에 실행된다.
		await new Promise(function (resolve) { $(resolve); });
		return $("#health-status").text();
	}

	QUnit.test("정상", async function (assert) {
		const body = { status: "ok", components: { api: "ok", clickhouse: "ok", postgres: "ok" } };
		assert.equal(await statusFor(200, body), "정상");
		assert.equal(requested, "GET /api/v1/health");
	});

	QUnit.test.each("503이면 준비되지 않은 DB만 표시", {
		clickhouse: [{ clickhouse: "unavailable", postgres: "ok" }, "DB 준비 안 됨: clickhouse"],
		postgres: [{ clickhouse: "ok", postgres: "unavailable" }, "DB 준비 안 됨: postgres"],
		"둘 다": [{ clickhouse: "unavailable", postgres: "unavailable" }, "DB 준비 안 됨: clickhouse, postgres"],
	}, async function (assert, [dbs, want]) {
		const body = { status: "degraded", components: { api: "ok", ...dbs }, code: "database_unavailable" };
		assert.equal(await statusFor(503, body), want);
	});

	QUnit.test("API 응답 없음", async function (assert) {
		assert.equal(await statusFor(0, ""), "API 응답 없음");
	});

	QUnit.test.each("components가 없는 오류", {
		JSON: [500, { code: "internal_error", message: "오류", details: null, request_id: "r" }],
		HTML: [502, "<h1>Bad Gateway</h1>"],
	}, async function (assert, [status, body]) {
		assert.equal(await statusFor(status, body), "상태 확인 실패");
	});
});
