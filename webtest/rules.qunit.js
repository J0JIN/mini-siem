QUnit.module("rules.js", function (hooks) {
	const HTML = "<img src=x onerror=alert(1)>";
	const { format } = MiniSIEM;
	const DOWN = { code: "rule_store_failed", message: "서버의 문구 " + HTML, details: {}, request_id: "r-1" };

	hooks.afterEach(async function (assert) {
		await visit("#/blank");
		assert.equal(network.count(), 0, "확인하지 않은 요청이 없음");
	});

	function ago(seconds) { return new Date(MiniSIEM.api.now() - seconds * 1000).toISOString(); }

	function run(seconds, code) { return { started_at: ago(seconds + 1), finished_at: ago(seconds), success: !code, error_code: code || "" }; }

	function rule(fields) {
		return {
			id: "r1", name: "규칙", description: "설명", enabled: false, query: "action=failure", window_seconds: 300, threshold: 5, group_by: "src_ip",
			severity: 4, cooldown_seconds: 600, schedule_seconds: 15, created_at: ago(9000), updated_at: ago(9000), last_run: null, ...fields,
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
		await take(LIST).reply(200, { items: [rule({ name: HTML, enabled: true }), rule({ id: "r2", group_by: "", window_seconds: 90, threshold: 1000 })] });
		assert.true(/^규칙 2개 중 1개 켜짐 · /.test(text("#rules-status")));
		assert.equal($("#rules-list a").first().text(), HTML);
		assert.equal($("#app-root img").length, 0);
		assert.deepEqual($("#rules-list small").map(function () { return $(this).text(); }).get(),
			["src_ip마다 5분 동안 5건 이상 · 15초마다 실행", "90초 동안 1,000건 이상 · 15초마다 실행"]);
		assert.deepEqual($("#rules-list [role=switch]").map(function () { return $(this).attr("aria-checked"); }).get(), ["true", "false"]);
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

	QUnit.test("켜지 못하면 꺼진 채로 보인다", async function (assert) {
		await list(rule());
		$("#rules-list [role=switch]").trigger("click");
		await take(GET).reply(200, rule());
		await take(PUT).reply(503, DOWN);
		assert.equal($("#rules-list [role=switch]").attr("aria-checked"), "false");
		assert.equal(text("#rules-list [role=switch]"), "꺼짐");
		assert.true(text("#rules-error").includes(DOWN.message));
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
		assert.deepEqual(post.body, { name: HTML, severity: 3, description: "", query: "action=failure", group_by: "", threshold: 5,
			window_seconds: 300, schedule_seconds: 60, cooldown_seconds: 600, enabled: false });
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
		await reading.reply(200, { items: [rule({ threshold: 7 })] });
		await openRule({ threshold: 9 });
		assert.equal($("#rule-threshold").val(), "9");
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
		assert.equal(text("#rule-check-status"), want);
		assert.equal($("#rule-result .state-warning").length, warnings);
		assert.equal($(".detections li").length, rows);
		assert.equal($("#rule-result .error-box").length, status === 200 ? 0 : 1);
	});

	QUnit.test("실행 중인 규칙이면 알리고 다시 시도할 수 있으며, 실행하면 마지막 실행을 다시 읽는다", async function (assert) {
		await openRule();
		$("#rule-run").trigger("click");
		await take("POST /api/v1/rules/r1/run").reply(409, { code: "rule_running", message: "이미 실행 중", details: {}, request_id: "r" });
		await takeSummary();
		await take(GET).reply(200, rule());
		assert.equal(text("#rule-result p"), "이미 실행 중");
		button("다시 시도").trigger("click");
		await take("POST /api/v1/rules/r1/run").reply(200, { ...SPAN, detections: [found()], truncated: false });
		await takeSummary();
		await take(GET).reply(200, rule({ last_run: run(1) }));
		assert.true(text("#rule-result").includes("Alert를 만들거나 갱신했습니다."));
		assert.true(text("#rule-state").includes("마지막 실행 성공"));
	});

	QUnit.test("떠나면 미리보기는 취소하고 실행은 취소하지 않는다", async function (assert) {
		await openRule();
		$("#rule-preview").trigger("click");
		const preview = take("POST /api/v1/rules/r1/preview");
		await visit("#/blank");
		assert.true(preview.aborted);
		await openRule();
		$("#rule-run").trigger("click");
		const running = take("POST /api/v1/rules/r1/run");
		await visit("#/blank");
		assert.false(running.aborted);
		await running.reply(200, { ...SPAN, detections: [], truncated: false });
		await takeSummary();
	});

	// ---- 삭제 ----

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
});
