QUnit.module("rules.js", function (hooks) {
	const HTML = "<img src=x onerror=alert(1)>";
	const { format } = MiniSIEM;
	const DOWN = { code: "rule_store_failed", message: "서버의 문구 " + HTML, details: {}, request_id: "r-1" };

	hooks.afterEach(async function (assert) {
		await visit("#/blank");
		assert.equal(network.count(), 0, "확인하지 않은 요청이 없음");
		assert.equal(reports(), "", "확인하지 않은 알림이 없음");
	});

	// 결과에 붙는 수집 상태의 글이 앞의 시험이 남긴 상단의 값에 따라 달라지지 않게 한다.
	const { ingest } = MiniSIEM;
	hooks.beforeEach(function () { MiniSIEM.ingest = function () { return { state: "ok" }; }; });
	hooks.afterEach(function () { MiniSIEM.ingest = ingest; });

	// 확인 창의 "실행"은 뜬 지 1초 뒤에 켜진다. 시험에서는 그 1초를 100ms로 줄이고, wait의 ms는 줄이기 전의 값으로 적는다.
	const SCALE = 10;
	hooks.before(function () { MiniSIEM.views.rules.armDelay /= SCALE; });
	hooks.after(function () { MiniSIEM.views.rules.armDelay *= SCALE; });
	function wait(ms) { return new Promise(function (resolve) { setTimeout(resolve, ms / SCALE); }); }

	// "지금 실행…"을 누르고 확인 창에서 "실행"을 누른다. 실행 직전의 다시 읽기에 답한다.
	async function runNow(fields) {
		$("#rule-run").trigger("click");
		await confirmRun(fields);
	}

	async function confirmRun(fields) {
		await wait(1200);
		$("#rule-run-confirm")[0].click(); // jQuery의 trigger와 달리 꺼진 버튼은 누르지 못한다.
		await take(GET).reply(200, rule(fields));
	}

	// 새로고침하거나 창을 닫을 때 브라우저가 물을지
	function asksBeforeLeaving() {
		const event = new Event("beforeunload", { cancelable: true });
		window.dispatchEvent(event);
		return event.defaultPrevented;
	}

	function ago(seconds) { return new Date(MiniSIEM.api.now() - seconds * 1000).toISOString(); }

	function run(seconds, code) { return { started_at: ago(seconds + 1), finished_at: ago(seconds), success: !code, error_code: code || "" }; }

	let UPDATED = ago(9000);
	hooks.beforeEach(function () { UPDATED = ago(9000); }); // 앞의 시험이 서버 시각을 바꿨을 수 있다.
	function rule(fields) {
		return {
			id: "r1", name: "규칙", description: "설명", enabled: false, query: "action=failure", window_seconds: 300, threshold: 5, group_by: "src_ip", distinct_field: "",
			severity: 4, cooldown_seconds: 600, schedule_seconds: 15, single_alert: false, created_at: UPDATED, updated_at: UPDATED, last_run: null, ...fields,
		};
	}

	// PUT의 본문. 서버는 모르는 필드를 거부한다.
	function body(fields) {
		const { id, created_at, updated_at, last_run, ...rest } = rule(fields);
		return rest;
	}

	function take(name) {
		const request = network.take();
		if (request.name !== name) throw new Error(name + "이 아님: " + request.name);
		return request;
	}
	const LIST = "GET /api/v1/rules", GET = "GET /api/v1/rules/r1", PUT = "PUT /api/v1/rules/r1", POST = "POST /api/v1/rules";

	async function list(...rules) {
		await visit("#/rules");
		await take(LIST).reply(200, { items: rules });
	}

	async function openRule(fields) {
		await visit("#/rules?id=r1");
		await take(GET).reply(200, rule(fields));
	}

	async function takeSummary() {
		const request = network.take();
		if (!request.name.startsWith("GET /api/v1/dashboard/summary?")) throw new Error("요약이 아님: " + request.name);
		await request.reply(503, {});
	}

	function button(text) { return $("#app-root button").filter(function () { return $(this).text() === text; }); }
	function text(selector) { return $(selector).text(); }
	function type(name, value) { $("#rule-" + name).val(value).trigger("input"); }
	function submit() { $("#rule-form").trigger("submit"); }
	function toggleButton(id) { return $((id ? "#rules-list li[data-id=" + id + "]" : "#app-root section:not([hidden])") + " [role=switch]"); }

	// 떠난 뒤에 온 실패의 알림. 읽고 닫는다.
	function reports() {
		const said = text("#app-reports");
		$("#app-reports button").trigger("click");
		return said;
	}

	// ---- 목록 ----

	QUnit.test("값을 글자 그대로 보여 주고, 실패는 빈 목록과 구분한다", async function (assert) {
		await visit("#/rules");
		assert.equal(text("#rules-status"), "불러오는 중…");
		await take(LIST).reply(503, DOWN);
		assert.equal(text("#rules-status"), "목록을 읽지 못했습니다.");
		assert.equal(text("#rules-error p"), DOWN.message);
		button("다시 시도").trigger("click");
		await take(LIST).reply(200, { items: [] });
		assert.true(text("#rules-status").startsWith("규칙이 없습니다."));
		$("#rules-refresh").trigger("click");
		await take(LIST).reply(200, { items: [rule({ name: HTML, enabled: true }), rule({ id: "r2", group_by: "", window_seconds: 90, threshold: 1000 }),
			rule({ id: "r3", group_by: "username", distinct_field: "src_ip", threshold: 3 })] });
		assert.true(/^규칙 3개 중 1개 켜짐 · /.test(text("#rules-status")));
		assert.equal($("#rules-list a").first().text(), HTML);
		assert.equal($("#app-root img").length, 0);
		assert.deepEqual($("#rules-list small").map(function () { return $(this).text(); }).get(),
			["src_ip마다 5분 동안 5건 이상 · 15초마다 실행", "90초 동안 1,000건 이상 · 15초마다 실행",
				"username마다 5분 동안 서로 다른 src_ip 3개 이상 · 15초마다 실행"]);
		assert.deepEqual($("#rules-list [role=switch]").map(function () { return $(this).attr("aria-checked"); }).get(), ["true", "false", "false"]);
	});

	// 실행 간격이 15초이므로 90초 넘게 실행되지 않으면 멈춘 것이다.
	QUnit.test.each("마지막 실행은 지금도 돌고 있을 때만 정상으로 보인다", {
		"방금 성공": [{ enabled: true }, [5], "ok", /^성공 · \d{4}/],
		"조금 늦음": [{ enabled: true }, [80], "ok", /^성공/],
		"오래전 성공": [{ enabled: true }, [100], "warning", /^멈춤: 1분 동안 실행되지 않음 · 마지막 실행 성공/],
		"실패": [{ enabled: true }, [5, "timeout"], "warning", /^실패: 시간 초과 · /],
		"모르는 실패": [{ enabled: true }, [5, "clickhouse:241"], "warning", /^실패: clickhouse:241 · /],
		"켠 뒤 한 번도 실행되지 않음": [{ enabled: true }, null, "warning", /^멈춤: 2시간 동안 실행되지 않음 · 실행한 적 없음$/],
		"방금 켬": [{ enabled: true, updated_at: ago(5) }, null, "unknown", /^저장한 뒤 실행 대기 중$/],
		"고치기 전의 성공": [{ enabled: true, updated_at: ago(5) }, [3600], "unknown", /^저장한 뒤 실행 대기 중 · 이전 실행 성공/],
		"꺼짐": [{}, [3600], "unknown", /^꺼짐 · 마지막 실행 성공/],
		"꺼짐, 마지막이 실패": [{}, [3600, "canceled"], "unknown", /^꺼짐 · 마지막 실행 실패: 실행이 취소됨/],
		"꺼짐, 실행 없음": [{}, null, "unknown", /^꺼짐 · 실행한 적 없음$/],
	}, async function (assert, [fields, last, state, want]) {
		await list(rule({ ...fields, last_run: last && run(...last) }));
		const $state = $("#rules-list li > .state");
		assert.true($state.hasClass("state-" + state), $state.attr("class"));
		assert.true(want.test($state.text()), $state.text());
	});

	// ---- 켜고 끄기 ----

	QUnit.test("세션이 끝난 뒤 같은 사용자가 다시 로그인해도 고치던 규칙의 폼이 남는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		type("query", "action=blocked");
		MiniSIEM.api.request("GET", "/x").catch(function () {});
		await take("GET /api/v1/x").reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
		assert.true($("#login-dialog")[0].open);
		$("#login-password").val("right");
		$("#login-form").trigger("submit");
		await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
		while (network.count()) { // 다시 들어온 화면이 읽는 것들
			const request = network.take();
			if (request.name === GET) await request.reply(200, rule());
			else if (request.name === LIST) await request.reply(200, { items: [rule()] });
			else await request.reply(503, {});
		}
		assert.deepEqual([$("#rule-threshold").val(), $("#rule-query").val()], ["7", "action=blocked"]);
		assert.true(asksBeforeLeaving());
		type("threshold", "5"); // 다음 시험에 남지 않게 되돌린다.
		type("query", "action=failure");
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("켜면 저장된 내용을 다시 읽어 enabled만 바꿔 보낸다", async function (assert) {
		await list(rule());
		$("#rules-list [role=switch]").trigger("focus").trigger("click").trigger("click");
		await take(GET).reply(200, rule());
		const put = take(PUT);
		assert.deepEqual(put.body, body({ enabled: true }));
		await put.reply(200, rule({ enabled: true, updated_at: ago(0) }));
		assert.equal($("#rules-list [role=switch]").attr("aria-checked"), "true");
		assert.equal(document.activeElement, $("#rules-list [role=switch]")[0]);
		assert.equal(text("#rules-notice"), "'규칙' 규칙을 켰습니다.");
	});

	// 서버는 켜고 끌 때 updated_at을 바꾸지 않는다. Alert의 관련 검색이 그 시각으로 검색식이 그대로인지 판단한다.
	QUnit.test("오래 꺼 둔 규칙을 켜면 멈춘 것이 아니라 실행을 기다리는 것으로 보인다", async function (assert) {
		await list(rule({ last_run: run(3600) }));
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ last_run: run(3600) }));
		await take(PUT).reply(200, rule({ enabled: true, last_run: run(3600) }));
		assert.true(/^저장한 뒤 실행 대기 중 · 이전 실행 성공/.test(text("#rules-list li > .state")), text("#rules-list li > .state"));
		// 목록을 다시 읽거나 편집 화면에서 미리 봐도 켠 시각을 잊지 않는다.
		$("#rules-refresh").trigger("click");
		await take(LIST).reply(200, { items: [rule({ enabled: true, last_run: run(3600) })] });
		assert.true(/^저장한 뒤 실행 대기 중/.test(text("#rules-list li > .state")), text("#rules-list li > .state"));
		await openRule({ enabled: true, last_run: run(3600) });
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, detections: [], truncated: false });
		await take(GET).reply(200, rule({ enabled: true, last_run: run(3600) }));
		assert.true(/^저장한 뒤 실행 대기 중/.test(text("#rule-state .actions > .state")), text("#rule-state .actions > .state"));
		// 켠 뒤 1초 안에 끝난 실행도 켠 뒤의 것이다.
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, detections: [], truncated: false });
		await take(GET).reply(200, rule({ enabled: true, last_run: run(0) }));
		assert.true(/^성공/.test(text("#rule-state .actions > .state")), text("#rule-state .actions > .state"));
	});

	QUnit.test("켜기의 응답을 받지 못한 사이 끝난 첫 실행은 켠 뒤의 실행이다", async function (assert) {
		await list(rule());
		toggleButton().trigger("click");
		await take(GET).reply(200, rule());
		const put = take(PUT), finished = run(0); // 보낸 뒤에 실행이 끝났다.
		const now = MiniSIEM.api.now;
		MiniSIEM.api.now = function () { return now() + 5000; }; // 답을 5초 기다렸다.
		try {
			await put.reply(0, "");
			await take(GET).reply(200, rule({ enabled: true, last_run: finished }));
		} finally { MiniSIEM.api.now = now; }
		assert.true(/^성공/.test(text("#rules-list li > .state")), text("#rules-list li > .state"));
	});

	QUnit.test("그사이 다른 곳에서 고친 규칙은 켜지 않고 바뀐 내용을 보여 준다", async function (assert) {
		await list(rule());
		$("#rules-list [role=switch]").trigger("click");
		await take(GET).reply(200, rule({ threshold: 1 }));
		assert.true(text("#rules-notice").startsWith("다른 곳에서"));
		assert.true(text("#rules-list small").includes("1건 이상"));
		assert.equal($("#rules-list [role=switch]").attr("aria-checked"), "false");
		$("#rules-list [role=switch]").trigger("click"); // 확인하고 다시 누른다.
		await take(GET).reply(200, rule({ threshold: 1 }));
		const put = take(PUT);
		assert.deepEqual(put.body, body({ threshold: 1, enabled: true }));
		await put.reply(200, rule({ threshold: 1, enabled: true }));
	});

	QUnit.test("다른 곳에서 이미 켰으면 요청을 보내지 않고 켜짐으로 보인다", async function (assert) {
		await list(rule());
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ enabled: true }));
		assert.equal(network.count(), 0);
		assert.equal(toggleButton().text(), "켜짐");
	});

	QUnit.test("켜면 켜진 규칙의 수도 바뀐다", async function (assert) {
		await list(rule(), rule({ id: "r2", enabled: true }));
		toggleButton("r1").trigger("click");
		await take(GET).reply(200, rule());
		await take(PUT).reply(200, rule({ enabled: true }));
		assert.true(text("#rules-status").startsWith("규칙 2개 중 2개 켜짐 · "), text("#rules-status"));
	});

	QUnit.test.each("거부된 요청은 켜지 못했다고 알린다", {
		"읽지 못함": [async function () { await take(GET).reply(503, DOWN); }],
		"서버가 거부": [async function () { await take(GET).reply(200, rule()); await take(PUT).reply(400, DOWN); }],
	}, async function (assert, [fail]) {
		await list(rule());
		toggleButton().trigger("click");
		await fail();
		assert.equal(toggleButton().text(), "꺼짐");
		assert.equal(text("#rules-error strong"), "'규칙' 규칙을 켜거나 끄지 못함");
		assert.true(text("#rules-error").includes(DOWN.message));
	});

	QUnit.test.each("켜는 요청의 결과를 모르면 다시 읽어 지금 상태를 보여 준다", {
		"서버 오류": [503, DOWN],
		"연결 끊김": [0, ""],
	}, async function (assert, [status, reply]) {
		await list(rule());
		const fail = async function () {
			toggleButton().trigger("click");
			await take(GET).reply(200, rule());
			await take(PUT).reply(status, reply);
		};
		await fail();
		assert.equal(toggleButton().text(), "켜는 중…", "다시 읽을 때까지 풀지 않는다");
		await take(GET).reply(200, rule());
		assert.equal(toggleButton().text(), "꺼짐");
		assert.equal(text("#rules-error strong"), "'규칙' 규칙을 켜라는 요청의 결과를 받지 못함");
		assert.true(text("#rules-error").includes("지금은 꺼져 있습니다."));

		await fail();
		await take(GET).reply(200, rule({ enabled: true }));
		assert.equal(toggleButton().text(), "켜짐");
		assert.equal(text("#rules-notice"), "'규칙' 규칙을 켰습니다.");
		assert.equal($("#rules-error").children().length, 0);
	});

	QUnit.test("다시 읽지도 못하면 켜짐이나 꺼짐으로 보이지 않고, 누르면 다시 확인한다", async function (assert) {
		await list(rule());
		toggleButton().trigger("click");
		await take(GET).reply(200, rule());
		await take(PUT).reply(0, "");
		await take(GET).reply(0, "");
		assert.equal(toggleButton().text(), "확인 못 함");
		assert.true(toggleButton().attr("aria-label").includes("확인 못 함"));
		assert.equal(text("#rules-list li > .state"), "켜졌는지 확인하지 못함");
		assert.true(text("#rules-status").startsWith("규칙 1개 중 0개 켜짐, 1개 확인 못 함"));
		assert.true(text("#rules-error").includes("켜졌는지 알 수 없습니다"));
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ enabled: true }));
		assert.equal(network.count(), 0);
		assert.equal(toggleButton().text(), "켜짐");
	});

	QUnit.test("늦게 온 켜기의 응답은 다른 곳의 focus를 빼앗지 않는다", async function (assert) {
		await list(rule());
		toggleButton().trigger("focus").trigger("click");
		await take(GET).reply(200, rule());
		$("#rules-refresh").trigger("focus");
		await take(PUT).reply(200, rule({ enabled: true }));
		assert.equal(document.activeElement.id, "rules-refresh");
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ enabled: true }));
		$("#rules-list a").trigger("focus");
		await take(PUT).reply(200, rule());
		assert.equal(document.activeElement, $("#rules-list a")[0], "같은 줄의 링크에 있었으면 링크로 돌아간다");

		await openRule();
		toggleButton().trigger("focus").trigger("click");
		await take(GET).reply(200, rule());
		$("#rule-name").trigger("focus");
		await take(PUT).reply(200, rule({ enabled: true }));
		assert.equal(document.activeElement.id, "rule-name");
		toggleButton().trigger("focus").trigger("click");
		await take(GET).reply(200, rule({ enabled: true }));
		await take(PUT).reply(200, rule());
		assert.equal(document.activeElement, toggleButton()[0], "그 버튼에 있었으면 남는다");
	});

	QUnit.test("켜는 중에 새로 고쳐도 실패를 규칙 이름과 함께 알린다", async function (assert) {
		await list(rule());
		toggleButton().trigger("click");
		const reading = take(GET);
		$("#rules-refresh").trigger("click");
		await take(LIST).reply(200, { items: [rule()] });
		assert.equal(toggleButton().text(), "켜는 중…");
		await reading.reply(503, DOWN);
		assert.true(reports().includes("'규칙' 규칙을 켜거나 끄지 못함"));
		assert.equal(toggleButton().text(), "꺼짐");

		toggleButton().trigger("click");
		const changed = take(GET);
		await visit("#/blank");
		await changed.reply(200, rule({ threshold: 1 }));
		assert.true(reports().includes("'규칙' 규칙을 켜거나 끄지 않음"), "다른 곳에서 고쳐 켜지 않은 것도 알린다");
	});

	// ---- 새 규칙 ----

	QUnit.test("새 규칙은 꺼진 상태로 저장하고 미리보기로 안내한다", async function (assert) {
		await visit("#/rules?id=new");
		assert.true($("#rule-check").prop("hidden"), "저장하기 전에는 미리 볼 수 없다");
		type("name", HTML);
		type("query", "action=failure");
		submit();
		assert.true($("#rule-form fieldset").prop("disabled"));
		const post = take(POST);
		assert.deepEqual(post.body, { name: HTML, severity: 3, description: "", query: "action=failure", group_by: "", distinct_field: "", threshold: 5,
			window_seconds: 300, schedule_seconds: 60, cooldown_seconds: 600, single_alert: false, enabled: false });
		const changed = hashChanged();
		await post.reply(201, rule({ name: HTML }));
		await changed;
		assert.equal(location.hash, "#/rules?id=r1");
		assert.true(text("#rules-notice").startsWith("꺼진 상태로 저장했습니다. 미리보기로 확인한 뒤 켜세요."));
		await take(GET).reply(200, rule({ name: HTML }));
		assert.false($("#rule-check").prop("hidden"));
		assert.equal(text("#rule-title"), HTML);
		await visit("#/rules?id=new");
		assert.equal($("#rule-name").val(), "", "저장한 내용이 남지 않는다");
	});

	QUnit.test("서로 다른 값을 세는 규칙을 고치고, 센 필드와 수로 탐지한 이유를 보여 준다", async function (assert) {
		const counted = { group_by: "username", distinct_field: "src_ip" };
		await visit("#/rules?id=r1");
		await take(GET).reply(200, rule({ group_by: "username" }));
		type("distinct_field", "username");
		submit();
		await take(GET).reply(200, rule({ group_by: "username" }));
		await take(PUT).reply(400, { code: "invalid_rule", message: "m", request_id: "r", details: { errors: [{ field: "distinct_field", message: "d" }] } });
		assert.equal(text("#rule-distinct_field-error"), "d");
		assert.equal(document.activeElement.id, "rule-distinct_field");
		type("distinct_field", "src_ip");
		submit();
		await take(GET).reply(200, rule({ group_by: "username" }));
		const put = take(PUT);
		assert.deepEqual(put.body, body(counted));
		await put.reply(200, rule(counted));

		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: true, detections: [found({ group_key: 'username="kim"', event_count: 1234, distinct_count: 3 })] });
		await take(GET).reply(200, rule(counted));
		assert.equal(text(".detections .number"), "서로 다른 src_ip 3개 · 이벤트 1,234건");
		assert.true(text("#rule-result .state-warning").includes("서로 다른 값이 많은 1개만"));
		assert.true(decodeURIComponent($(".detections a").attr("href").replace(/\+/g, " ")).includes('q=action=failure username="kim"&'), "그룹의 모든 이벤트를 찾는다");
	});

	QUnit.test("오류는 해당 입력 옆에 보이고 입력한 내용은 남는다", async function (assert) {
		await visit("#/rules?id=new");
		type("query", "😀 a=(");
		type("window_seconds", "");
		type("cooldown_seconds", "1.5");
		submit();
		const post = take(POST);
		assert.equal(post.body.window_seconds, 0);
		await post.reply(400, { code: "invalid_rule", message: "m", request_id: "r", details: { errors: [
			{ field: "cooldown_seconds", message: "c" }, { field: "query", message: HTML, position: 5 }] } });
		assert.equal(text("#rule-query-error p"), "5번째 글자: " + HTML);
		assert.equal(text("#rule-query-error mark"), "(");
		assert.equal(text("#rule-cooldown_seconds-error"), "c");
		assert.deepEqual($("#rule-form [aria-invalid]").map(function () { return this.id; }).get(), ["rule-query", "rule-cooldown_seconds"]);
		assert.equal(document.activeElement.id, "rule-query", "폼의 첫 오류로 간다");
		assert.true(text("#rule-form-error").includes("2곳을 고치세요: 검색식, 재알림 억제 시간 (초)"), text("#rule-form-error"));
		assert.equal($("#rule-query").val(), "😀 a=(");
		assert.equal($("#rule-cooldown_seconds").val(), "1.5");
		submit();
		assert.equal($("#rule-form [aria-invalid]").length, 0);
		await take(POST).reply(503, DOWN);
		assert.equal($("#rule-query").val(), "😀 a=(");
		assert.true(text("#rule-form-error").includes("이미 만들어졌을 수 있습니다"));
		$("#rule-revert").trigger("click");
	});

	QUnit.test("저장하지 않고 떠난 수정은 돌아오면 되살린다", async function (assert) {
		await openRule();
		type("query", "action=blocked");
		await list(rule());
		await openRule({ last_run: run(5) });
		assert.equal($("#rule-query").val(), "action=blocked");
		assert.equal(text("#rules-notice"), "저장하지 않은 수정을 되살렸습니다.");
		$("#rule-revert").trigger("click");
		assert.equal($("#rule-query").val(), "action=failure");
		await list(rule());
		await openRule();
		assert.equal($("#rule-query").val(), "action=failure");
		assert.equal(text("#rules-notice"), "");
	});

	QUnit.test("저장하지 않은 수정이 있으면 새로고침하기 전에 묻는다", async function (assert) {
		await openRule();
		assert.false(asksBeforeLeaving(), "고친 것이 없으면 묻지 않는다");
		type("query", "action=blocked");
		assert.true(asksBeforeLeaving(), "폼의 수정");
		$("#rule-revert").trigger("click");
		assert.false(asksBeforeLeaving(), "수정을 취소한 뒤");

		type("query", "action=blocked");
		await list(rule());
		assert.true(asksBeforeLeaving(), "떠난 규칙의 수정");
		await visit("#/rules?id=new");
		type("name", "새 규칙");
		await visit("#/blank");
		assert.true(asksBeforeLeaving(), "다른 화면에서도");

		// 저장하면 남지 않는다.
		await visit("#/rules?id=new");
		$("#rule-revert").trigger("click");
		await openRule();
		assert.true(asksBeforeLeaving());
		submit();
		await take(GET).reply(200, rule());
		await take(PUT).reply(200, rule({ query: "action=blocked" }));
		assert.false(asksBeforeLeaving(), "저장한 뒤");

		// 지운 규칙의 수정도 남지 않는다.
		type("threshold", "7");
		assert.true(asksBeforeLeaving());
		$("#rule-delete").trigger("click");
		$("#rule-delete-confirm").trigger("click");
		const changed = hashChanged();
		await take("DELETE /api/v1/rules/r1").reply(204);
		await changed;
		await take(LIST).reply(200, { items: [] });
		assert.false(asksBeforeLeaving(), "삭제한 뒤");
	});

	QUnit.test("떠난 사이 서버에 같은 내용이 저장됐으면 되살리지 않는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		await visit("#/blank");
		await openRule({ threshold: 7 });
		assert.equal(text("#rules-notice"), "");
		assert.true($("#rule-dirty").prop("hidden"));
		assert.false($("#rule-preview").prop("disabled"));
	});

	QUnit.test("되살린 새 규칙도 저장하고 나면 남지 않는다", async function (assert) {
		await visit("#/rules?id=new");
		type("name", "a");
		await visit("#/blank");
		await visit("#/rules?id=new");
		assert.equal($("#rule-name").val(), "a");
		submit();
		const changed = hashChanged();
		await take(POST).reply(201, rule());
		await changed;
		await take(GET).reply(200, rule());
		await visit("#/rules?id=new");
		assert.equal($("#rule-name").val(), "");
	});

	// ---- 수정 ----

	QUnit.test("고친 필드만 바꾸고 나머지와 켜짐은 저장된 그대로 보낸다", async function (assert) {
		const odd = { description: "한 줄\r\n두 줄", name: "이름\t", enabled: true }; // textarea는 줄바꿈을 바꿔 돌려준다.
		await openRule(odd);
		assert.true($("#rule-dirty").prop("hidden"), "넣기만 한 값은 수정이 아니다");
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule({ ...odd, enabled: false })); // 그사이 다른 곳에서 껐다.
		const put = take(PUT);
		assert.deepEqual(put.body, body({ ...odd, enabled: false, threshold: 7 }));
		await put.reply(200, rule({ ...odd, enabled: false, threshold: 7 }));
		assert.equal(text("#rules-notice"), "저장했습니다. 규칙은 꺼져 있습니다.");
		assert.true($("#rule-dirty").prop("hidden"));
	});

	QUnit.test("다른 곳에서 고친 규칙은 덮지 않고 무엇이 바뀌었는지 보여 준다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule({ query: HTML }));
		assert.equal(network.count(), 0, "저장하지 않았다");
		assert.equal(text("#rule-form-error li"), "검색식: " + HTML);
		assert.equal($("#rule-threshold").val(), "7");

		button("지금 입력한 내용으로 덮어쓰기").trigger("click");
		await take(GET).reply(200, rule({ query: "또 바뀜" }));
		assert.equal(text("#rule-form-error li"), "검색식: 또 바뀜", "확인한 뒤 또 바뀌었으면 다시 묻는다");
		button("지금 입력한 내용으로 덮어쓰기").trigger("click");
		await take(GET).reply(200, rule({ query: "또 바뀜" }));
		const put = take(PUT);
		assert.deepEqual(put.body, body({ threshold: 7 }));
		await put.reply(200, rule({ threshold: 7 }));
		assert.equal($("#rule-form-error").children().length, 0);
	});

	QUnit.test("저장된 내용을 불러오면 그 내용에서 다시 고친다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule({ query: "host=a" }));
		button("내 수정을 버리고 저장된 내용 불러오기").trigger("click");
		assert.equal($("#rule-query").val(), "host=a");
		assert.equal($("#rule-threshold").val(), "5");
		assert.equal($("#rule-form-error").children().length, 0);
	});

	QUnit.test("응답을 받지 못한 저장이 이미 반영됐으면 다시 보내지 않는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		await take(PUT).reply(0, "");
		assert.true(text("#rule-form-error").includes("연결 끊김"));
		assert.equal($("#rule-threshold").val(), "7");
		submit();
		await take(GET).reply(200, rule({ threshold: 7 }));
		assert.true(text("#rules-notice").startsWith("저장했습니다."));
	});

	QUnit.test("저장하는 중에 떠나도 저장은 취소하지 않고, 끝나면 되살릴 것이 없다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await visit("#/rules");
		const reading = take(LIST);
		assert.false(put.aborted);
		await put.reply(200, rule({ threshold: 7 }));
		assert.equal(text("#rules-notice"), "", "떠난 화면의 알림은 보이지 않는다");
		assert.true(reading.aborted);
		await take(LIST).reply(200, { items: [rule({ threshold: 7 })] });
		await openRule({ threshold: 9 });
		assert.equal($("#rule-threshold").val(), "9");
	});

	QUnit.test("저장하는 중에 연 다른 규칙과 새 규칙의 폼은 잠기지 않는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await visit("#/rules?id=r2");
		await take("GET /api/v1/rules/r2").reply(200, rule({ id: "r2" }));
		assert.false($("#rule-form fieldset").prop("disabled"));
		assert.false($("#rule-form [type=submit]").prop("disabled"));
		await visit("#/rules?id=new");
		assert.false($("#rule-form fieldset").prop("disabled"));
		await put.reply(200, rule({ threshold: 7 }));
		assert.equal($("#rule-threshold").val(), "5", "새 규칙의 폼은 그대로다");
	});

	QUnit.test.each("떠난 뒤에 저장하지 못한 것은 규칙 이름과 함께 알리고 입력은 남긴다", {
		"다른 곳에서 고침": [200, rule({ threshold: 1 }), "규칙을 저장하지 못함", "다른 곳에서 규칙을 고쳤습니다"],
		"다시 읽지 못함": [503, DOWN, "규칙을 저장하지 못함", DOWN.message],
		"거부됨": [400, DOWN, "규칙을 저장하지 못함", DOWN.message],
		"모름": [503, DOWN, "규칙이 저장됐는지 알 수 없음", DOWN.message, true],
	}, async function (assert, [status, reply, title, message, sent]) {
		await openRule();
		type("threshold", "7");
		submit();
		if (sent) await take(GET).reply(200, rule());
		const request = take(sent ? PUT : GET);
		await visit("#/blank");
		await request.reply(status, reply);
		assert.true(text("#app-reports strong").startsWith("'규칙' " + title), text("#app-reports strong"));
		assert.true(text("#app-reports").includes(message));
		assert.equal($("#app-reports a").attr("href"), "#/rules?id=r1");
		await visit("#/overview");
		await takeSummary();
		assert.notEqual(reports(), "", "화면을 옮겨도 남는다");
		assert.equal(document.activeElement.id, "app-reports");
		await openRule();
		assert.equal($("#rule-threshold").val(), "7");
		$("#rule-revert").trigger("click");
	});

	QUnit.test("폼은 네 묶음이고 억제 시간은 Alert의 단위와 한 묶음이며, 저장하는 중에는 묶음의 입력란이 모두 잠긴다", async function (assert) {
		await openRule();
		const ids = function (selector) { return $(selector).map(function () { return this.id.slice(5); }).get(); };
		assert.deepEqual($("#rule-form .rule-group").map(function () { return $(this).children("legend").text() + ": " + ids($(this).find("input, select, textarea")).join(" "); }).get(), [
			"기본: name severity description", "탐지 조건: query group_by distinct_field threshold window_seconds", "Alert 만들기: single_alert   cooldown_seconds", "실행: schedule_seconds"]);
		const fields = ids("#rule-form :is(input, select, textarea)");
		// 단위의 값은 숨은 입력란(single_alert)에 있고 이름 없는 둘은 그것을 고르는 라디오다.
		assert.deepEqual(fields, ["name", "severity", "description", "query", "group_by", "distinct_field", "threshold", "window_seconds", "single_alert", "", "", "cooldown_seconds", "schedule_seconds"]);
		const locked = function () { return ids("#rule-form :is(input, select, textarea):disabled"); };
		assert.deepEqual(locked(), []);
		type("threshold", "7");
		submit();
		assert.deepEqual(locked(), fields);
		assert.true($("#rule-form [type=submit], #rule-revert, #rule-delete").is(function () { return this.matches(":disabled"); }));
		assert.equal($("#rule-form :is(button):not(:disabled)").length, 0, "저장, 수정 취소, 삭제");
		await take(GET).reply(200, rule());
		await take(PUT).reply(503, DOWN);
		assert.deepEqual(locked(), [], "묶음만 따로 잠긴 채 남지 않는다");
		assert.equal($("#rule-form fieldset:disabled").length, 0);
		$("#rule-revert").trigger("click"); // 고친 것을 남기지 않는다.
	});

	QUnit.test("저장하는 중에 떠났다가 돌아오면 잠겨 있고, 결과를 폼에 알린다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await visit("#/blank");
		await openRule();
		assert.true($("#rule-form fieldset").prop("disabled"));
		assert.equal($("#rule-threshold").val(), "7");
		await put.reply(503, DOWN);
		assert.false($("#rule-form fieldset").prop("disabled"));
		assert.true(text("#rule-form-error").includes(DOWN.message));
		submit();
		await take(GET).reply(200, rule());
		const again = take(PUT);
		await visit("#/blank");
		await openRule();
		await again.reply(200, rule({ threshold: 7 }));
		assert.true(text("#rules-notice").startsWith("저장했습니다."));
		assert.true($("#rule-dirty").prop("hidden"));
	});

	QUnit.test("새 규칙을 저장하는 중에 떠났다가 와도 두 번 만들지 않는다", async function (assert) {
		await visit("#/rules?id=new");
		type("name", "a");
		submit();
		const post = take(POST);
		await list(rule());
		await visit("#/rules?id=new");
		submit();
		assert.equal(network.count(), 0);
		await list(rule());
		await post.reply(201, rule({ id: "r2", name: "a" }));
		assert.equal($("#rules-list li").length, 2, "목록에 더한다");
		await visit("#/rules?id=new");
		assert.equal($("#rule-name").val(), "");
		type("name", "b");
		submit();
		const failed = take(POST);
		await visit("#/blank");
		await failed.reply(0, "");
		const said = reports();
		assert.true(said.includes("'b' 새 규칙이 저장됐는지 알 수 없음") && said.includes("목록에 있는지 먼저 확인"), said);
		await visit("#/rules?id=new");
		$("#rule-revert").trigger("click");
	});

	QUnit.test("저장이 끝날 때 읽는 중이던 화면은 다시 읽는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		let put = take(PUT);
		await visit("#/rules");
		const old = take(LIST);
		await put.reply(200, rule({ threshold: 7 }));
		assert.true(old.aborted);
		await take(LIST).reply(200, { items: [rule({ threshold: 7 })] });

		await openRule({ threshold: 7 });
		type("threshold", "8");
		submit();
		await take(GET).reply(200, rule({ threshold: 7 }));
		put = take(PUT);
		await visit("#/blank");
		await visit("#/rules?id=r1");
		const stale = take(GET);
		await put.reply(200, rule({ threshold: 8 }));
		assert.true(stale.aborted);
		await take(GET).reply(200, rule({ threshold: 8 }));
		assert.equal($("#rule-threshold").val(), "8");
		assert.equal($("#rule-loading").length, 0);
	});

	QUnit.test("저장이 끝날 때 다른 화면에 있으면 아무것도 읽지 않는다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await visit("#/rules");
		const reading = take(LIST);
		await visit("#/blank");
		assert.true(reading.aborted);
		await put.reply(200, rule({ threshold: 7 }));
		assert.equal(network.count(), 0);
	});

	QUnit.test("늦게 온 앞의 규칙은 다른 규칙의 폼을 덮지 않는다", async function (assert) {
		await visit("#/rules?id=r1");
		const first = take(GET);
		await visit("#/rules?id=r2");
		assert.true(first.aborted);
		await take("GET /api/v1/rules/r2").reply(200, rule({ id: "r2", name: "둘째" }));
		await first.reply(200, rule());
		assert.equal($("#rule-name").val(), "둘째");
	});

	QUnit.test("없는 규칙", async function (assert) {
		await visit("#/rules?id=r1");
		await take(GET).reply(404, { code: "rule_not_found", message: "없음", details: {}, request_id: "r" });
		assert.equal(text("#rules-error p"), "없음");
		assert.true($("#rule-body").prop("hidden"));
	});

	QUnit.test("고치던 규칙을 다른 곳에서 지웠으면 볼 수 없는 수정 때문에 묻지 않는다", async function (assert) {
		await openRule();
		type("query", "action=blocked");
		await list();
		assert.true(asksBeforeLeaving());
		await visit("#/rules?id=r1");
		await take(GET).reply(404, { code: "rule_not_found", message: "없음", details: {}, request_id: "r" });
		assert.true($("#rule-body").prop("hidden"));
		assert.false(asksBeforeLeaving());
	});

	// ---- 겹친 변경 ----
	// PUT은 전체 교체라, 같은 규칙을 바꾸는 요청이 겹치면 이미 성공으로 알린 수정이 되돌아간다.

	QUnit.test("켜는 중에는 저장하지 않고, 끝난 뒤의 저장은 켜진 규칙에 더한다", async function (assert) {
		await openRule();
		toggleButton().trigger("click");
		await take(GET).reply(200, rule());
		const put = take(PUT);
		type("threshold", "9");
		submit();
		assert.equal(network.count(), 0, "저장을 시작하지 않는다");
		assert.true($("#rule-form [type=submit]").prop("disabled"));
		assert.true($("#rule-delete").prop("disabled"));
		assert.true(text("#rule-working").startsWith("켜는 중"), "이유를 알린다");
		await put.reply(200, rule({ enabled: true }));
		assert.equal(text("#rule-working"), "");
		assert.equal($("#rule-threshold").val(), "9", "입력은 남는다");
		submit();
		await take(GET).reply(200, rule({ enabled: true }));
		const save = take(PUT);
		assert.deepEqual(save.body, body({ threshold: 9, enabled: true }));
		await save.reply(200, rule({ threshold: 9, enabled: true }));
	});

	QUnit.test("저장하는 중에는 켜지 않고, 끝난 뒤에 켜면 저장한 내용으로 켠다", async function (assert) {
		await openRule();
		type("threshold", "9");
		submit();
		toggleButton().trigger("click");
		await take(GET).reply(200, rule());
		const put = take(PUT);
		toggleButton().trigger("click");
		assert.equal(network.count(), 0, "켜기를 시작하지 않는다");
		assert.equal(text("#app-root [role=switch]"), "저장하는 중…");
		assert.equal(toggleButton().attr("aria-disabled"), "true");
		await put.reply(200, rule({ threshold: 9 }));
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ threshold: 9 }));
		const on = take(PUT);
		assert.deepEqual(on.body, body({ threshold: 9, enabled: true }));
		await on.reply(200, rule({ threshold: 9, enabled: true }));
	});

	// 서버는 대문자 id도 받고 소문자로 응답한다.
	QUnit.test("대문자 주소로 열어도 저장과 켜기가 겹치지 않고, 켠 결과가 보인다", async function (assert) {
		const next = function (name) {
			const request = network.take();
			if (request.name.toLowerCase() !== name.toLowerCase()) throw new Error(name + "이 아님: " + request.name);
			return request;
		};
		await visit("#/rules?id=R1");
		await next(GET).reply(200, rule());
		type("threshold", "9");
		submit();
		await next(GET).reply(200, rule());
		const put = next(PUT);
		toggleButton().trigger("click");
		assert.equal(network.count(), 0, "켜기를 시작하지 않는다");
		while (network.count()) await network.take().reply(503, DOWN);
		await put.reply(200, rule({ threshold: 9 }));
		toggleButton().trigger("click");
		await next(GET).reply(200, rule({ threshold: 9 }));
		await next(PUT).reply(200, rule({ threshold: 9, enabled: true }));
		assert.equal(toggleButton().text(), "켜짐");
	});

	QUnit.test("저장하는 중에 목록으로 가도 그 규칙만 켤 수 없고, 끝나면 저장한 내용이 보인다", async function (assert) {
		await openRule();
		type("threshold", "9");
		submit();
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await list(rule(), rule({ id: "r2" }));
		toggleButton("r1").trigger("click");
		assert.equal(network.count(), 0);
		assert.equal(toggleButton("r1").text(), "저장하는 중…");
		assert.true(text("#rules-notice").includes("저장하는 중"), "누르면 이유를 알린다");
		toggleButton("r2").trigger("click");
		await take("GET /api/v1/rules/r2").reply(200, rule({ id: "r2" }));
		await take("PUT /api/v1/rules/r2").reply(200, rule({ id: "r2", enabled: true }));
		await put.reply(200, rule({ threshold: 9 }));
		assert.true($("#rules-list small").first().text().includes("9건 이상"));
		assert.equal(toggleButton("r1").text(), "꺼짐");
		toggleButton("r1").trigger("click");
		await take(GET).reply(200, rule({ threshold: 9 }));
		const on = take(PUT);
		assert.deepEqual(on.body, body({ threshold: 9, enabled: true }));
		await on.reply(200, rule({ threshold: 9, enabled: true }));
	});

	QUnit.test("목록에서 켜는 중에 다른 화면에 갔다가 편집으로 와도 저장하거나 지울 수 없다", async function (assert) {
		await list(rule());
		toggleButton().trigger("click");
		await take(GET).reply(200, rule());
		const put = take(PUT);
		await visit("#/blank");
		await openRule();
		type("threshold", "9");
		submit();
		assert.equal(network.count(), 0);
		assert.true($("#rule-delete").prop("disabled"));
		await put.reply(200, rule({ enabled: true }));
		assert.equal(toggleButton().attr("aria-checked"), "true", "돌아온 화면에도 반영한다");
		assert.false($("#rule-delete").prop("disabled"));
		submit();
		await take(GET).reply(200, rule({ enabled: true }));
		const save = take(PUT);
		assert.deepEqual(save.body, body({ threshold: 9, enabled: true }));
		await save.reply(200, rule({ threshold: 9, enabled: true }));
	});

	// ---- 미리보기와 실행 ----

	function found(fields) {
		return { group_key: "src_ip=10.0.0.8", event_count: 1234, first_seen: "2026-12-24T00:00:00Z", last_seen: "2026-12-24T00:01:00Z", evidence_event_ids: [], ...fields };
	}
	const SPAN = { from: "2026-12-24T00:00:00Z", to: "2026-12-24T00:05:00Z" };

	QUnit.test("미리보기는 저장된 규칙의 결과이고, 고치는 중에는 할 수 없다", async function (assert) {
		await openRule();
		$("#rule-preview").trigger("click");
		assert.true($("#rule-run").prop("disabled"));
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false,
			detections: [found(), found({ group_key: 'username="' + HTML + '"' }), found({ group_key: "username sha256:" + "0".repeat(64) })] });
		await take(GET).reply(200, rule());
		assert.equal(text("#rule-check-status"), "미리보기 결과: 임계치를 넘은 그룹 3개");
		assert.true(text("#rule-result").includes("저장된 규칙으로 평가했습니다. Alert는 만들지 않았습니다."));
		assert.equal($("#app-root img").length, 0);
		const $links = $(".detections a");
		assert.equal($links.length, 2, "해시로 바뀐 그룹은 검색할 수 없다");
		assert.equal($links.attr("href"), format.link("search", { q: "action=failure src_ip=10.0.0.8", ...SPAN }));

		assert.false($("#rule-preview").prop("disabled"));
		type("threshold", "7");
		assert.true($("#rule-preview").prop("disabled"));
		assert.true($("#rule-run").prop("disabled"));
		assert.false($("#rule-dirty").prop("hidden"));
		type("threshold", "5");
		assert.false($("#rule-preview").prop("disabled"));
	});

	QUnit.test.each("0건, 잘린 결과, 실패를 구분한다", {
		"0건": [200, { ...SPAN, detections: [], truncated: false }, "미리보기 결과: 임계치를 넘은 그룹이 없습니다.", 0, 0],
		"잘림": [200, { ...SPAN, detections: Array(1000).fill(found()), truncated: true }, "미리보기 결과: 임계치를 넘은 그룹 1,000개 이상", 1, 100],
		"실패": [503, { code: "evaluation_timeout", message: "m", details: {}, request_id: "r" }, "미리 보지 못했습니다.", 0, 0],
	}, async function (assert, [status, body, want, warnings, rows]) {
		await openRule();
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(status, body);
		if (status === 200) await take(GET).reply(200, rule());
		assert.equal(text("#rule-check-status"), want);
		assert.equal($("#rule-result .state-warning").length, warnings);
		assert.equal($(".detections li").length, rows);
		assert.equal($("#rule-result .error-box").length, status === 200 ? 0 : 1);
	});

	QUnit.test("실행 중인 규칙이면 알리고 다시 시도할 수 있으며, 실행하면 마지막 실행을 다시 읽는다", async function (assert) {
		await openRule();
		await runNow();
		await take("POST /api/v1/rules/r1/run").reply(409, { code: "rule_running", message: "이미 실행 중", details: {}, request_id: "r" });
		await takeSummary();
		await take(GET).reply(200, rule());
		assert.equal(text("#rule-result p"), "이미 실행 중");
		button("다시 시도").trigger("click");
		assert.equal(network.count(), 0, "다시 시도도 먼저 묻는다");
		await confirmRun();
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, detections: [found()], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule({ last_run: run(1) }));
		assert.true(text("#rule-result").includes("Alert를 만들거나 갱신했습니다."));
		assert.true(text("#rule-state").includes("마지막 실행 성공"));
	});

	QUnit.test("지금 실행은 확인 창에서 실행을 눌러야 하고, 창이 뜬 직후에는 실행이 눌리지 않는다", async function (assert) {
		const named = { name: "규칙 " + HTML };
		await openRule(named);
		const dialog = $("#rule-run-dialog")[0], confirm = $("#rule-run-confirm")[0];
		assert.equal(text("#rule-run"), "지금 실행…");
		$("#rule-run").trigger("focus").trigger("click");
		assert.true(dialog.open);
		assert.equal(document.activeElement.id, "rule-run-cancel", "열리면 취소에 있다");
		assert.equal(text("#rule-run-name"), "'규칙 " + HTML + "'");
		assert.equal($("#rule-run-name img").length, 0);
		// 두 번 눌러 둘째 누름이 같은 자리에 뜬 실행에 닿은 것과 같다.
		confirm.click();
		await wait(400);
		confirm.click();
		assert.true(dialog.open);
		assert.equal(network.count(), 0, "뜬 직후의 누름은 실행하지 않는다");
		await wait(200);
		$("#rule-run-cancel").trigger("click");
		assert.false(dialog.open);
		assert.equal(document.activeElement.id, "rule-run", "닫히면 누른 버튼으로 돌아온다");

		// 닫았다가 바로 다시 열어도 앞 창의 타이머가 새 창을 일찍 켜지 않는다.
		$("#rule-run").trigger("click");
		await wait(600);
		assert.true(confirm.disabled, "앞 창을 연 지 1초가 지났다");
		confirm.click();
		assert.equal(network.count(), 0);
		await wait(700);
		assert.false(confirm.disabled);
		confirm.click();
		confirm.click();
		assert.false(dialog.open);
		await take(GET).reply(200, rule(named));
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule(named));
		assert.equal(text("#rule-check-status"), "실행 결과: 임계치를 넘은 그룹이 없습니다.");
	});

	QUnit.test("확인 창이 떠 있는 동안 화면을 떠나거나 내용이 바뀌면 실행하지 않는다", async function (assert) {
		await openRule();
		$("#rule-run").trigger("click");
		const confirm = $("#rule-run-confirm")[0], dialog = $("#rule-run-dialog")[0];
		await wait(1200);
		await list(rule()); // 다시 로그인했을 때도 주소를 다시 읽어 같은 길로 닫힌다.
		assert.false(dialog.open, "주소가 바뀌면 닫는다");
		confirm.click();

		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		await visit("#/blank");
		confirm.click();
		$("#rule-run-confirm").trigger("click");

		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		type("threshold", "7"); // 창이 떠 있는 동안 화면의 내용이 창을 열 때와 달라졌다.
		$("#rule-run-confirm")[0].click();
		assert.false($("#rule-run-dialog")[0].open);
		assert.true(text("#rules-notice").includes("실행하지 않았습니다"));
		assert.equal(network.count(), 0, "어느 쪽도 실행하지 않는다");
		type("threshold", "5"); // 초안을 남기지 않는다.
	});

	QUnit.test.each("실행 직전에 규칙을 다시 읽어, 창에 적은 규칙이 아니거나 읽지 못하면 실행하지 않는다", {
		"다른 곳에서 고침": [200, { name: "바뀐 이름", query: "action=blocked", updated_at: ago(1) }, "다른 곳에서 '규칙' 규칙을 고쳐 실행하지 않았습니다. 지금 내용을 다시 읽었습니다. 확인한 뒤 다시 누르세요."],
		"다시 읽지 못함": [503, null, "규칙을 다시 읽지 못해 실행하지 않았습니다."],
		"삭제됨": [404, null, "'규칙' 규칙이 삭제되어 실행하지 않았습니다."],
	}, async function (assert, [status, fields, want]) {
		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		$("#rule-run-confirm")[0].click();
		assert.true($("#rule-run").prop("disabled"), "다시 읽는 동안 다른 작업을 막는다");
		await take(GET).reply(status, fields ? rule(fields) : DOWN);
		assert.equal(network.count(), 0, "실행을 보내지 않는다");
		assert.equal(text("#rule-check-status"), want);
		// 읽지 못한 이유는 다른 실패처럼 보여 주고, 다시 시도는 확인 창을 거친다.
		assert.equal(text("#rule-result .error-box p"), status === 503 ? DOWN.message : "");
		assert.equal($("#rule-result .error-box img").length, 0);
		assert.equal(button("다시 시도").length, status === 503 ? 1 : 0);
		if (status === 503) {
			assert.true(text("#rule-result .error-box").includes("요청 ID r-1"));
			button("다시 시도").trigger("click");
			assert.true($("#rule-run-dialog")[0].open);
			$("#rule-run-cancel").trigger("click");
		}
		assert.equal($("#rule-query").val(), fields ? "action=blocked" : "action=failure", "고친 내용을 보여 준다");
		assert.false($("#rule-run").prop("disabled"));
		// 새 내용을 보고 다시 누르면 그 규칙을 실행한다.
		$("#rule-run").trigger("click");
		assert.equal(text("#rule-run-name"), fields ? "'바뀐 이름'" : "'규칙'");
		await confirmRun(fields || {});
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule(fields || {}));
		assert.equal(text("#rule-check-status"), "실행 결과: 임계치를 넘은 그룹이 없습니다.");
	});

	QUnit.test("실행을 확인한 뒤 떠났는데 규칙이 바뀌어 있었으면 실행하지 않은 것을 알린다", async function (assert) {
		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		$("#rule-run-confirm")[0].click();
		const read = take(GET);
		await visit("#/blank");
		await read.reply(200, rule({ updated_at: ago(1) }));
		assert.equal(network.count(), 0);
		const said = reports();
		assert.true(said.includes("'규칙' 규칙을 실행하지 않음") && said.includes("다른 곳에서 '규칙' 규칙을 고쳐 실행하지 않았습니다."), said);
		assert.false(said.includes("다시 읽었습니다") || said.includes("다시 누르세요"), "떠난 화면의 일은 말하지 않는다");

		// 다시 읽지 못한 이유도 알린다.
		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		$("#rule-run-confirm")[0].click();
		const failing = take(GET);
		await visit("#/blank");
		await failing.reply(503, DOWN);
		assert.true(reports().includes("'규칙' 규칙을 다시 읽지 못해 실행하지 않음"));
	});

	QUnit.test("다시 읽는 동안 폼을 고쳤으면 새 내용을 읽었다고 하지 않는다", async function (assert) {
		await openRule();
		$("#rule-run").trigger("click");
		await wait(1200);
		$("#rule-run-confirm")[0].click();
		type("threshold", "7");
		await take(GET).reply(200, rule({ query: "action=blocked", updated_at: ago(1) }));
		assert.equal(text("#rule-check-status"), "다른 곳에서 '규칙' 규칙을 고쳐 실행하지 않았습니다.");
		assert.equal($("#rule-query").val(), "action=failure", "고치던 폼은 그대로다");
		type("threshold", "5");
		assert.equal(network.count(), 0);
		await visit("#/blank");
		await openRule(); // 초안을 남기지 않는다.
	});

	QUnit.test("실행이 꺼져 있을 때 누르기 시작해 켜진 뒤에 뗀 누름은 실행하지 않고, 키보드로는 실행한다", async function (assert) {
		await openRule();
		const dialog = $("#rule-run-dialog")[0], confirm = $("#rule-run-confirm")[0];
		const press = function () { confirm.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })); };
		const release = function () { confirm.dispatchEvent(new PointerEvent("click", { bubbles: true, detail: 1 })); };
		$("#rule-run").trigger("click");
		press(); // 꺼진 버튼이 이 이벤트를 내지 않는 브라우저에서도 같다. 아래의 둘째 창이 그 경우다.
		await wait(1200);
		assert.false(confirm.disabled);
		release();
		assert.true(dialog.open);
		$("#rule-run-cancel").trigger("click");

		$("#rule-run").trigger("click");
		await wait(1200);
		release(); // 누르기 시작한 것은 앞 창에서다.
		assert.true(dialog.open);
		assert.equal(network.count(), 0);
		press();
		release();
		assert.false(dialog.open, "켜진 뒤에 누르기 시작하면 받는다");
		await take(GET).reply(200, rule());
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule());

		// Enter를 누르고 있어도 창이 열리고 닫히기를 되풀이하지 않는다.
		for (const id of ["rule-run", "rule-run-cancel"]) {
			assert.false($("#" + id)[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", repeat: true, bubbles: true, cancelable: true })), id);
			assert.true($("#" + id)[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })), id);
		}
	});

	QUnit.test("실패한 뒤의 다시 시도는 폼을 고쳤거나 다른 작업 중이면 창을 열지 않고 까닭을 알린다", async function (assert) {
		await openRule();
		await runNow();
		await take("POST /api/v1/rules/r1/run").reply(503, DOWN);
		await takeSummary();
		await take(GET).reply(200, rule());
		const dialog = $("#rule-run-dialog")[0];
		type("threshold", "7");
		button("다시 시도").trigger("click");
		assert.false(dialog.open);
		assert.equal(text("#rules-notice"), "저장하지 않은 수정이 있습니다. 저장한 뒤에 실행할 수 있습니다.");
		assert.equal(document.activeElement.id, "rules-notice");
		type("threshold", "5");

		toggleButton().trigger("click");
		const reading = take(GET);
		button("다시 시도").trigger("click");
		assert.false(dialog.open);
		assert.equal(text("#rules-notice"), "이 규칙은 켜는 중입니다. 끝난 뒤 다시 누르세요.");
		await reading.reply(503, DOWN);
		assert.equal(network.count(), 0);
	});

	QUnit.test.each("평가한 때에 수집이 멈춰 있었으면 결과 아래에 알린다", {
		정상: [{ state: "ok", age: 4000, at: 0, failed: false }, ""],
		"갱신하지 못한 정상": [{ state: "ok", age: 4000, at: 0, failed: true }, ""],
		"이벤트 없음": [{ state: "empty", age: 0, at: 0, failed: false }, ""],
		멈춤: [{ state: "stalled", age: 12 * 60 * 1000, at: 0, failed: false },
			"수집이 멈춰 있습니다(마지막 이벤트 12분 전). 평가한 구간의 이벤트가 빠져 결과가 실제보다 적을 수 있습니다."],
		"갱신하지 못한 멈춤": [{ state: "stalled", age: 12 * 60 * 1000, at: Date.parse("2026-12-24T00:05:00Z"), failed: true },
			"마지막으로 확인했을 때(" + format.range(Date.parse("2026-12-24T00:05:00Z")) + ") 수집이 멈춰 있었습니다(마지막 이벤트 12분 전). 평가한 구간의 이벤트가 빠져 결과가 실제보다 적을 수 있습니다."],
		"읽지 못함": [{ state: "unknown" }, "수집 상태를 확인하지 못했습니다. 평가한 구간에 이벤트가 다 들어왔는지 알 수 없습니다."],
		// 절전에서 돌아와 새 값을 기다리는 동안이다.
		"오래된 정상": [{ state: "ok", age: 4000, at: 0, failed: false, old: true }, "수집 상태를 확인하지 못했습니다. 평가한 구간에 이벤트가 다 들어왔는지 알 수 없습니다."],
		"오래된 멈춤": [{ state: "stalled", age: 12 * 60 * 1000, at: Date.parse("2026-12-24T00:05:00Z"), failed: false, old: true },
			"마지막으로 확인했을 때(" + format.range(Date.parse("2026-12-24T00:05:00Z")) + ") 수집이 멈춰 있었습니다(마지막 이벤트 12분 전). 평가한 구간의 이벤트가 빠져 결과가 실제보다 적을 수 있습니다."],
		"오래된 이벤트 없음": [{ state: "empty", age: 0, at: 0, failed: false, old: true }, ""],
		// 갱신에 계속 실패해 오래된 정상 값이다. 방금 실패한 값("갱신하지 못한 정상")과 다르다.
		"갱신하지 못한 오래된 정상": [{ state: "ok", age: 4000, at: 0, failed: true, old: true }, "수집 상태를 확인하지 못했습니다. 평가한 구간에 이벤트가 다 들어왔는지 알 수 없습니다."],
	}, async function (assert, [state, want]) {
		await openRule();
		MiniSIEM.ingest = function () { return state; };
		for (const action of ["preview", "run"]) {
			if (action === "run") await runNow();
			else $("#rule-preview").trigger("click");
			await take("POST /api/v1/rules/r1/" + action).reply(200, { ...SPAN, detections: [found()], truncated: false });
			if (action === "run") await takeSummary();
			await take(GET).reply(200, rule());
			assert.equal(text("#rule-result .ingest-note"), want, action);
			assert.equal($("#rule-result > :last-child").is(".ingest-note"), !!want, "결과의 아래다");
		}
		// 나중에 상태가 바뀌어도 이미 낸 결과의 글은 그대로다.
		MiniSIEM.ingest = function () { return { state: "ok" }; };
		MiniSIEM.refresh();
		await takeSummary();
		assert.equal(text("#rule-result .ingest-note"), want);
	});

	QUnit.test("결과 아래의 글은 상단이 마지막으로 읽은 수집 상태를 그대로 쓴다", async function (assert) {
		MiniSIEM.ingest = ingest; // 고정하지 않은 값이다.
		await openRule();
		const read = async function (status, seconds) {
			MiniSIEM.refresh();
			const request = network.take();
			if (!request.name.startsWith("GET /api/v1/dashboard/summary?")) throw new Error("요약이 아님: " + request.name);
			await request.reply(status, { from: ago(900), to: ago(0), events: { last_ingested_at: ago(seconds), error: null }, alerts: { open: 0, error: null } },
				"Date: " + new Date(MiniSIEM.api.now()).toUTCString());
		};
		const note = async function () {
			$("#rule-preview").trigger("click");
			await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, detections: [found()], truncated: false });
			await take(GET).reply(200, rule());
			return text("#rule-result .ingest-note");
		};
		await read(200, 12 * 60 + 30);
		assert.equal(await note(), "수집이 멈춰 있습니다(마지막 이벤트 12분 전). 평가한 구간의 이벤트가 빠져 결과가 실제보다 적을 수 있습니다.");
		await read(503, 0);
		assert.true(/^마지막으로 확인했을 때\(.+\) 수집이 멈춰 있었습니다\(마지막 이벤트 12분 전\)\./.test(await note()), text("#rule-result .ingest-note"));
		await read(200, 10);
		assert.equal(await note(), "");
	});

	QUnit.test("떠나면 미리보기는 취소하고 실행은 취소하지 않는다", async function (assert) {
		await openRule();
		$("#rule-preview").trigger("click");
		const preview = take("POST /api/v1/rules/r1/preview");
		await visit("#/blank");
		assert.true(preview.aborted);
		await openRule();
		await runNow();
		const running = take("POST /api/v1/rules/r1/run");
		await visit("#/blank");
		assert.false(running.aborted);
		await running.reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
	});

	QUnit.test.each("평가한 검색식을 알 수 없으면 검색 링크를 만들지 않는다", {
		"다른 곳에서 고침": [200, rule({ query: "action=blocked", updated_at: ago(1) }), "규칙이 바뀌었습니다"],
		"다시 읽지 못함": [503, DOWN, "확인하지 못했습니다"],
	}, async function (assert, [status, reply, want]) {
		await openRule();
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await take(GET).reply(status, reply);
		assert.true(text("#rule-result .state-warning").includes(want));
		assert.equal($(".detections li").length, 1);
		assert.equal($(".detections a").length, 0);
		if (status === 200) assert.equal($("#rule-query").val(), "action=blocked");
	});

	QUnit.test("미리 보거나 실행하는 중에는 입력할 수 있어도 저장과 다른 실행은 할 수 없다", async function (assert) {
		await openRule();
		$("#rule-preview").trigger("click");
		const preview = take("POST /api/v1/rules/r1/preview");
		type("threshold", "7");
		submit();
		toggleButton().trigger("click");
		assert.equal(network.count(), 0);
		await preview.reply(503, DOWN);
		type("threshold", "5");
		await runNow();
		const running = take("POST /api/v1/rules/r1/run");
		type("threshold", "7");
		type("threshold", "5");
		assert.true($("#rule-preview").prop("disabled"));
		assert.true($("#rule-run").prop("disabled"));
		assert.true(text("#rule-working").startsWith("실행하는 중"));
		await running.reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
		assert.true($("#rule-run").prop("disabled"), "마지막 실행을 읽을 때까지");
		await take(GET).reply(200, rule());
		assert.false($("#rule-run").prop("disabled"));
	});

	QUnit.test("실행하는 중에 목록으로 가면 끝난 뒤 그 줄에 반영하고, 실패는 알린다", async function (assert) {
		await openRule();
		await runNow();
		let running = take("POST /api/v1/rules/r1/run");
		await list(rule());
		await running.reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule({ last_run: run(1) }));
		assert.true(text("#rules-list li > .state").includes("마지막 실행 성공"));

		await openRule();
		await runNow();
		running = take("POST /api/v1/rules/r1/run");
		await visit("#/blank");
		await running.reply(503, DOWN);
		await takeSummary();
		assert.true(reports().includes("'규칙' 규칙을 실행한 결과를 받지 못함"));
	});

	// ---- 삭제 ----

	QUnit.test("삭제하는 중에 목록으로 가면 켤 수 없고, 끝나면 목록을 다시 읽는다", async function (assert) {
		await openRule();
		const start = function () {
			$("#rule-delete").trigger("click");
			$("#rule-delete-confirm").trigger("click");
			return take("DELETE /api/v1/rules/r1");
		};
		let request = start();
		await list(rule());
		toggleButton().trigger("click");
		assert.equal(network.count(), 0);
		await request.reply(409, DOWN);
		assert.true(reports().includes("'규칙' 규칙을 삭제하지 못함"));
		await openRule();
		request = start();
		await list(rule());
		await request.reply(204, "");
		await take(LIST).reply(200, { items: [] });
		assert.equal($("#rules-list li").length, 0);
	});

	QUnit.test("삭제는 확인을 거치고, 실패하면 남고, 이미 지워졌으면 끝낸다", async function (assert) {
		await openRule({ name: HTML });
		$("#rule-delete").trigger("click");
		assert.true($("#rule-delete-dialog")[0].open);
		assert.equal(document.activeElement.id, "rule-delete-cancel");
		assert.equal(text("#rule-delete-name"), "'" + HTML + "'");
		$("#rule-delete-cancel").trigger("click");
		assert.false($("#rule-delete-dialog")[0].open);
		assert.equal(network.count(), 0);

		$("#rule-delete").trigger("click");
		$("#rule-delete-confirm").trigger("click");
		await take("DELETE /api/v1/rules/r1").reply(503, DOWN);
		assert.equal(text("#rule-delete-error strong"), "'" + HTML + "' 규칙이 삭제됐는지 알 수 없음");
		assert.true(text("#rule-delete-error").includes(DOWN.message));
		$("#rule-delete-confirm").trigger("click");
		const changed = hashChanged();
		await take("DELETE /api/v1/rules/r1").reply(404, { code: "rule_not_found", message: "없음", details: {}, request_id: "r" });
		await changed;
		assert.equal(location.hash, "#/rules");
		assert.false($("#rule-delete-dialog")[0].open);
		assert.true(text("#rules-notice").includes("규칙을 삭제했습니다."));
		await take(LIST).reply(200, { items: [] });
	});

	QUnit.test("본문이 없는 204도 삭제한 것이다", async function (assert) {
		await openRule();
		$("#rule-delete").trigger("click");
		$("#rule-delete-confirm").trigger("click");
		const changed = hashChanged();
		await take("DELETE /api/v1/rules/r1").reply(204, "");
		await changed;
		await take(LIST).reply(200, { items: [] });
		assert.equal($("#rules-error").children().length, 0);
	});
	// ---- Alert의 단위 (single_alert) ----
	// PUT은 전체 교체라 이 값을 빼면 서버가 false로 만든다. 규칙을 바꾸는 길마다 본문을 확인한다.

	function unit(value) { $("[name=rule-unit][value=" + value + "]").prop("checked", true).trigger("input"); }
	function units() { return $("[name=rule-unit]").map(function () { return this.checked; }).get(); }
	const SINGLE = { single_alert: true };

	QUnit.test.each("규칙에 하나인 규칙을 켜고 꺼도 단위를 그대로 보낸다", { "목록에서 켬": [false, true], "목록에서 끔": [true, true], "폼에서 켬": [false, false], "폼에서 끔": [true, false] },
		async function (assert, [enabled, inList]) {
			if (inList) await list(rule({ ...SINGLE, enabled: enabled }));
			else await openRule({ ...SINGLE, enabled: enabled });
			toggleButton(inList ? "r1" : "").trigger("click");
			await take(GET).reply(200, rule({ ...SINGLE, enabled: enabled }));
			const put = take(PUT);
			assert.deepEqual(put.body, body({ ...SINGLE, enabled: !enabled }));
			assert.strictEqual(put.body.single_alert, true);
			await put.reply(200, rule({ ...SINGLE, enabled: !enabled }));
			if (inList) assert.true(text("#rules-list small").endsWith(" · Alert는 규칙에 하나"));
		});

	QUnit.test("다른 필드만 고쳐 저장해도 단위를 그대로 보내고, 단위를 바꾸면 바꾼 값을 보낸다", async function (assert) {
		await openRule(SINGLE);
		assert.deepEqual(units(), [false, true]);
		assert.deepEqual($("[name=rule-unit]").map(function () { return $("#" + $(this).attr("aria-labelledby")).text(); }).get(), ["그룹마다 하나", "규칙에 하나"], "이름은 짧은 글만이다. 설명은 따로 잇는다");
		assert.true($("#" + $("[name=rule-unit]").eq(1).attr("aria-describedby")).text().startsWith("억제 시간 동안"));
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule(SINGLE));
		let put = take(PUT);
		assert.deepEqual(put.body, body({ ...SINGLE, threshold: 7 }));
		await put.reply(200, rule({ ...SINGLE, threshold: 7 }));
		unit(false);
		assert.false($("#rule-dirty").prop("hidden"), "단위만 바꿔도 저장하지 않은 수정이다");
		submit();
		await take(GET).reply(200, rule({ ...SINGLE, threshold: 7 }));
		put = take(PUT);
		assert.deepEqual(put.body, body({ threshold: 7, single_alert: false }));
		await put.reply(200, rule({ threshold: 7 }));
		assert.deepEqual(units(), [true, false]);
		assert.true($("#rule-dirty").prop("hidden"));
	});

	QUnit.test("새 규칙은 그룹마다 하나가 기본이고, 규칙에 하나를 고르면 그렇게 만든다", async function (assert) {
		await visit("#/rules?id=new");
		assert.deepEqual(units(), [true, false]);
		assert.true($("[name=rule-unit]").eq(1).prop("disabled"), "그룹 필드가 비어 고를 수 없다");
		assert.true(text("#rule-single_alert-hint").startsWith("그룹 필드가 비어 있어 \"규칙에 하나\"를 고를 수 없습니다."));
		type("name", "n");
		type("query", "a=b");
		type("group_by", "username");
		assert.false($("[name=rule-unit]").eq(1).prop("disabled"));
		assert.equal(text("#rule-single_alert-hint"), "이미 만든 Alert는 바뀌지 않습니다.");
		unit(true);
		assert.true($("#rule-unit-change").prop("hidden"), "저장된 값이 없으면 바꾼 것이 아니다");
		submit();
		const post = take(POST);
		assert.deepEqual([post.body.single_alert, post.body.group_by, post.body.enabled], [true, "username", false]);
		const changed = hashChanged();
		await post.reply(201, rule({ ...SINGLE, group_by: "username" }));
		await changed;
		await take(GET).reply(200, rule({ ...SINGLE, group_by: "username" }));
		assert.deepEqual(units(), [false, true]);
	});

	QUnit.test("단위에 따라 억제 시간의 뜻과 그룹 필드의 안내가 바뀌고, 저장된 값과 다르면 무슨 일이 생기는지 적는다", async function (assert) {
		await openRule();
		assert.true(text("#rule-cooldown_seconds-hint").startsWith("10분. 같은 그룹의 Alert를 이 시간 동안 새로 만들지 않습니다. 평가 구간(300초) 이상"));
		assert.deepEqual([text("#rule-group-unit"), $("#rule-unit-change").prop("hidden")], ["", true]);
		assert.true($("[name=rule-unit]").eq(1).siblings("small").text().endsWith("예: src_ip 17개가 걸리면 \"src_ip 17개\"인 Alert 1건"));
		unit(true);
		assert.true(text("#rule-cooldown_seconds-hint").startsWith("10분. 이 시간 동안 새로 걸린 그룹을 Alert 하나에 더합니다. 10분이면 09:00에 만든 Alert는 09:10까지 새 그룹을 받습니다. 그 뒤에도"));
		assert.true(text("#rule-cooldown_seconds-hint").endsWith("평가 구간(300초) 이상, 30일(2,592,000초) 이하"));
		assert.equal(text("#rule-group-unit"), "그룹 필드를 바꾸면 그 뒤의 그룹은 새 Alert에 모입니다.");
		assert.equal(text("#rule-unit-change"), "단위를 바꿔 저장하면, 지금 억제 중인 그룹이 새 방식으로 한 번 더 나옵니다. Alert 1건으로 나옵니다. 놓치는 것은 없습니다.");
		// 예의 시각은 입력한 값으로 셈한다. 받침이 없는 "초" 뒤는 "면"이다.
		const said = function (seconds) { type("cooldown_seconds", seconds); return text("#rule-cooldown_seconds-hint").match(/더합니다\. (.*?)그 뒤에도/)[1]; };
		assert.equal(said("90"), "90초면 09:00에 만든 Alert는 09:01:30까지 새 그룹을 받습니다. ");
		assert.equal(said("7200"), "2시간이면 09:00에 만든 Alert는 11:00까지 새 그룹을 받습니다. ");
		assert.equal(said("86400"), "24시간이면 09:00에 만든 Alert는 다음 날 09:00까지 새 그룹을 받습니다. ");
		assert.equal(said("2592000"), "720시간이면 09:00에 만든 Alert는 30일 뒤 09:00까지 새 그룹을 받습니다. ");
		assert.equal(said(""), "", "셈할 수 없으면 예를 적지 않는다");
		type("group_by", "username");
		assert.true($("[name=rule-unit]").eq(0).siblings("small").text().endsWith("예: username 17개가 걸리면 Alert 17건"), "필드 이름 뒤에 조사를 붙이지 않는다");
		$("#rule-revert").trigger("click");
		assert.deepEqual([units(), $("#rule-unit-change").prop("hidden")], [[true, false], true], "수정 취소는 단위도 되돌린다");

		// 끌 때의 글
		await visit("#/blank");
		await openRule(SINGLE);
		unit(false);
		assert.equal(text("#rule-unit-change"), "단위를 바꿔 저장하면, 지금 억제 중인 그룹이 새 방식으로 한 번 더 나옵니다. 그룹 수만큼 나옵니다(17개면 Alert 17건). 놓치는 것은 없습니다.");
		$("#rule-revert").trigger("click");
	});

	QUnit.test("경고가 보이지 않는 다른 까닭의 단위 오류는 상자로 보이고, 다시 읽어 저장된 단위가 바뀌면 바꿔 저장한다는 글도 다시 그린다", async function (assert) {
		await openRule();
		assert.deepEqual([text("#rule-unit-change"), text("#rule-unit-warning-text")], ["", ""], "해당하지 않는 글은 비어 있다. 숨겨도 설명으로는 읽힌다");
		unit(true);
		assert.true(text("#rule-unit-change").startsWith("단위를 바꿔 저장하면"));
		submit();
		await take(GET).reply(200, rule());
		await take(PUT).reply(400, { code: "invalid_rule", message: "m", request_id: "r",
			details: { errors: [{ field: "cooldown_seconds", message: "c" }, { field: "single_alert", message: "서버의 까닭 " + HTML }] } });
		assert.equal(text("#rule-single_alert-error"), "서버의 까닭 " + HTML);
		assert.equal($("#rule-single_alert-error img").length, 0);
		assert.true(text("#rule-form-error").includes("2곳을 고치세요: Alert의 단위, 재알림 억제 시간 (초)"), "화면의 순서로 적는다");
		assert.equal(document.activeElement, $("[name=rule-unit]")[1], "focus는 화면에서 먼저인 단위다");
		type("threshold", "9");
		assert.equal($("#rule-unit").attr("aria-invalid"), "true", "상자로 보인 오류는 저장할 때까지 둔다");
		// 켜려는데 그사이 다른 곳에서 단위를 바꿨다. 폼은 그대로이고, 이제 저장된 값과 같으므로 글은 사라진다.
		toggleButton().trigger("click");
		await take(GET).reply(200, rule({ ...SINGLE, updated_at: new Date().toISOString() }));
		assert.deepEqual([units(), $("#rule-threshold").val(), text("#rule-unit-change"), $("#rule-unit-change").prop("hidden")], [[false, true], "9", "", true]);
		$("#rule-revert").trigger("click");
	});

	QUnit.test("규칙에 하나를 고른 채 그룹 필드를 비우면 고른 것을 바꾸지 않고 경고하며, 서버의 오류는 단위에 보인다", async function (assert) {
		await openRule(SINGLE);
		assert.true($("#rule-unit-warning").prop("hidden"));
		type("group_by", "");
		assert.deepEqual(units(), [false, true], "몰래 바꾸지 않는다");
		assert.false($("[name=rule-unit]").eq(1).prop("disabled"));
		assert.false($("#rule-unit-warning").prop("hidden"));
		assert.equal(text("#rule-unit-warning"), "그룹 필드가 비어 있으면 \"규칙에 하나\"로 저장할 수 없습니다. 그룹 필드를 쓰거나 \"그룹마다 하나\"를 고르세요.");
		submit();
		await take(GET).reply(200, rule(SINGLE));
		const put = take(PUT);
		assert.deepEqual([put.body.single_alert, put.body.group_by], [true, ""], "판정은 서버가 한다");
		await put.reply(400, { code: "invalid_rule", message: "m", request_id: "r", details: { errors: [{ field: "single_alert", message: "서버의 까닭 " + HTML }] } });
		assert.equal(text("#rule-single_alert-error"), "", "보이는 경고 줄이 같은 말을 한다. 서버의 오류 상자를 따로 만들지 않는다");
		assert.true(text("#rule-form-error").includes("1곳을 고치세요: Alert의 단위"));
		assert.equal(document.activeElement, $("[name=rule-unit]")[1], "고른 라디오로 간다");
		assert.deepEqual([$("#rule-unit").attr("aria-invalid"), $("[name=rule-unit][aria-invalid]").length], ["true", 0], "단추 하나가 아니라 묶음이 틀렸다");
		assert.true($("#rule-unit").attr("aria-describedby").split(" ").includes("rule-unit-warning-text"), "경고는 낭독기에도 읽힌다");
		// 그룹 필드를 채우면 까닭이 없어진다. 저장하기 전에도 표시를 지운다.
		type("group_by", "src_ip");
		assert.deepEqual([$("#rule-unit").attr("aria-invalid"), $("#rule-unit-warning").prop("hidden"), text("#rule-unit-warning-text")], [undefined, true, ""], "숨긴 경고는 글도 비운다");
		type("group_by", "");
		unit(false);
		assert.true($("#rule-unit-warning").prop("hidden"));
		assert.equal(text("#rule-unit-change"), "단위를 바꿔 저장하면, 지금 억제 중인 그룹이 새 방식으로 한 번 더 나옵니다. Alert 1건으로 나옵니다. 놓치는 것은 없습니다.", "그룹 필드가 비면 어느 쪽이든 1건이다");
		assert.true($("[name=rule-unit]").eq(1).prop("disabled"), "이제 고를 수 없다");
		submit();
		assert.equal($("#rule-form [aria-invalid]").length, 0);
		await take(GET).reply(200, rule(SINGLE));
		await take(PUT).reply(200, rule({ group_by: "" }));
	});

	QUnit.test("다른 곳에서 단위를 바꿨으면 저장도 켜기도 덮지 않고 바뀐 값을 이름으로 보인다", async function (assert) {
		await openRule();
		type("threshold", "7");
		submit();
		await take(GET).reply(200, rule(SINGLE));
		assert.equal(network.count(), 0, "저장하지 않았다");
		assert.equal(text("#rule-form-error li"), "Alert의 단위: 규칙에 하나");
		button("내 수정을 버리고 저장된 내용 불러오기").trigger("click");
		assert.deepEqual(units(), [false, true]);

		await visit("#/blank");
		await list(rule());
		toggleButton("r1").trigger("click");
		await take(GET).reply(200, rule(SINGLE));
		assert.equal(network.count(), 0, "켜지 않았다");
		assert.true(text("#rules-notice").startsWith("다른 곳에서 '규칙' 규칙을 고쳤습니다. 켜거나 끄지 않고"));
		assert.true(text("#rules-list small").endsWith(" · Alert는 규칙에 하나"));
	});

	QUnit.test("저장하지 않고 떠난 단위의 수정도 돌아오면 되살린다", async function (assert) {
		await openRule();
		unit(true);
		await visit("#/rules");
		await take(LIST).reply(200, { items: [rule()] });
		assert.false(text("#rules-list small").includes("규칙에 하나"), "저장된 값은 그대로다");
		await openRule();
		assert.deepEqual(units(), [false, true]);
		assert.equal(text("#rules-notice"), "저장하지 않은 수정을 되살렸습니다.");
		$("#rule-revert").trigger("click");
		assert.deepEqual(units(), [true, false]);
	});

	QUnit.test("규칙에 하나인 규칙의 미리보기, 실행을 묻는 창, 실행한 뒤의 글은 Alert 하나에 모인다고 적는다", async function (assert) {
		await openRule(SINGLE);
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false, detections: [found(), found({ group_key: "src_ip=10.0.0.9" })] });
		await take(GET).reply(200, rule(SINGLE));
		assert.equal(text("#rule-check-status"), "미리보기 결과: 임계치를 넘은 그룹 2개", "결과의 글은 지금과 같다");
		assert.true(text("#rule-result").includes("실행하면 이 가운데 억제 중이 아닌 그룹이 Alert 하나에 모입니다. 이 규칙의 닫지 않은 Alert가 억제 시간(10분) 안에 있으면 거기에 더하고, 없으면 새로 만듭니다."));
		assert.false(text("#rule-result").includes("1건"), "미리보기는 어느 그룹이 억제 중인지 모른다");
		$("#rule-run").trigger("click");
		assert.equal(text("#rule-run-what"), "임계치를 넘은 그룹이 있으면 Alert 1건에 모아 만들거나 열려 있는 Alert에 더하고, 실행 이력을 남깁니다. 꺼져 있는 규칙도 실행합니다. 만든 Alert는 지울 수 없습니다.");
		await confirmRun(SINGLE);
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await takeSummary();
		await take(GET).reply(200, rule(SINGLE));
		assert.true(text("#rule-result").includes("Alert 1건을 만들었거나, 열려 있는 Alert에 그룹을 더하거나 값을 갱신했습니다. 억제 시간 안에 이미 닫은 Alert에 있던 그룹은 다시 나오지 않습니다."));
		assert.equal($("#rule-result p a").attr("href"), format.link("alerts", { rule_id: "r1" }));
		assert.false(text("#rule-result").includes("실행하면 이 가운데"));
		// 평가한 뒤 규칙이 바뀌어 있어도(검색 링크는 없음) 글의 단위는 평가를 부탁한 규칙의 것이다.
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await take(GET).reply(200, rule({ ...SINGLE, updated_at: "2026-12-25T00:00:00Z" }));
		assert.true(text("#rule-result").includes("검색 링크를 만들지 않았습니다"));
		assert.true(text("#rule-result").includes("Alert 하나에 모입니다"));
	});

	QUnit.test.each("화면을 연 뒤 다른 곳에서 단위가 바뀐 규칙을 미리 보면 글은 지금 저장된 단위와 억제 시간을 따른다", { "하나로 바뀜": true, "그룹마다로 바뀜": false }, async function (assert, single) {
		await openRule(single ? {} : SINGLE);
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await take(GET).reply(200, rule({ ...SINGLE, single_alert: single, cooldown_seconds: 1200, updated_at: "2026-12-25T00:00:00Z" }));
		assert.true(text("#rule-result").includes("검색 링크를 만들지 않았습니다"));
		assert.equal(text("#rule-result").includes("Alert 하나에 모입니다"), single);
		assert.equal(text("#rule-result").includes("억제 시간(20분)"), single);
	});

	QUnit.test("실행한 뒤의 글은 그사이 다른 곳에서 단위가 바뀌어도 실행을 부탁한 규칙의 단위를 따른다", async function (assert) {
		await openRule(SINGLE);
		$("#rule-run").trigger("click");
		await confirmRun(SINGLE);
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await takeSummary();
		await take(GET).reply(200, rule({ ...SINGLE, single_alert: false, updated_at: "2026-12-25T00:00:00Z" }));
		assert.true(text("#rule-result").includes("Alert 1건을 만들었거나"));
	});

	QUnit.test("그룹마다 하나인 규칙의 미리보기, 창, 실행한 뒤의 글은 지금과 같다", async function (assert) {
		await openRule();
		$("#rule-preview").trigger("click");
		await take("POST /api/v1/rules/r1/preview").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await take(GET).reply(200, rule());
		assert.false(text("#rule-result").includes("Alert 하나에"));
		$("#rule-run").trigger("click");
		assert.equal(text("#rule-run-what"), "임계치를 넘은 그룹이 있으면 Alert를 만들고 실행 이력을 남깁니다. 꺼져 있는 규칙도 실행합니다. 만든 Alert는 지울 수 없습니다.");
		await confirmRun();
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, truncated: false, detections: [found()] });
		await takeSummary();
		await take(GET).reply(200, rule());
		assert.true(text("#rule-result").includes("Alert를 만들거나 갱신했습니다. 억제 시간 안에 이미 닫은 Alert는 바뀌지 않습니다."));
		assert.equal($("#rule-result p a").length, 0);
	});
});
