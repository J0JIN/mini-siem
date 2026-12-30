QUnit.module("alerts.js", function (hooks) {
	const HTML = "<img src=x onerror=alert(1)>";
	const RULE = "11111111-0000-4000-8000-000000000000";
	const { format } = MiniSIEM;

	hooks.afterEach(async function (assert) {
		await visit("#/blank");
		assert.equal(network.count(), 0, "확인하지 않은 요청이 없음");
		// 저장하지 않은 메모와 담당자 입력은 화면을 떠나도 남는다. 다음 시험에 섞이지 않게 시험이 치우고 끝낸다.
		assert.false(asksBeforeLeaving(), "저장하지 않은 글을 남기지 않음");
	});

	// 새로고침하거나 창을 닫을 때 브라우저가 물을지
	function asksBeforeLeaving() {
		const event = new Event("beforeunload", { cancelable: true });
		window.dispatchEvent(event);
		return event.defaultPrevented;
	}

	function alert(i, fields) {
		return {
			id: "a" + i, rule_id: RULE, rule_name: "규칙 이름", severity: 4, status: "open", group_key: "src_ip=10.0.0.8", title: "Alert " + i, summary: "",
			first_seen: "2026-12-24T01:00:00Z", last_seen: "2026-12-24T01:04:00.5Z", event_count: 7, evidence_event_ids: ["e1", "e2"], assignee: "",
			created_at: "2026-12-24T01:05:00.123456Z", updated_at: "2026-12-24T01:05:00.123456Z", ...fields,
		};
	}

	function event(id, fields) {
		return { id: id, timestamp: "2026-12-24T01:04:00.5Z", source_type: "auth", source: "s", severity: 3, message: "m " + id, attributes: {}, ...fields };
	}

	function detail(fields, evidence) {
		return alert(1, { notes: [], evidence: { events: [event("e1", { message: HTML }), event("e2", { timestamp: "2026-12-24T00:59:00Z" })], missing_event_ids: [], error: null, ...evidence }, ...fields });
	}

	function rule(fields) {
		return { id: RULE, name: "규칙 이름", query: "action=failure", updated_at: "2026-12-24T01:00:00Z", ...fields };
	}

	const DOWN = { code: "alert_store_failed", message: "서버의 문구 " + HTML, details: {}, request_id: "r-1" };

	// ---- 요청 ----

	function take(name) {
		const request = network.take();
		const [path, query] = request.name.split("?");
		if (path !== name) throw new Error(name + "이 아님: " + request.name);
		request.params = Object.fromEntries(new URLSearchParams(query));
		return request;
	}

	// 화면에 들어가면 규칙 목록과 Alert 목록을 읽는다.
	async function start(hash) {
		await visit(hash);
		await take("GET /api/v1/rules").reply(200, { items: [{ id: RULE, name: HTML }] });
		return take("GET /api/v1/alerts");
	}

	async function openDetail(fields, evidence, ruleStatus, ruleBody) {
		await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1), alert(2)], next_cursor: null });
		await take("GET /api/v1/alerts/a1").reply(200, detail(fields, evidence));
		await take("GET /api/v1/rules/" + RULE).reply(ruleStatus || 200, ruleBody || rule());
	}

	async function takeSummary() { // MiniSIEM.refresh가 보낸 상단의 요청
		const request = take("GET /api/v1/dashboard/summary");
		await request.reply(503, {});
	}

	function button(text) { return $("#app-root button").filter(function () { return $(this).text() === text; }); }
	function texts($all) { return $all.map(function () { return $(this).text(); }).get(); }
	function status() { return $("#alerts-status").text(); }
	function drawer() { return $("#alert-drawer")[0]; }
	function target(link) {
		const [path, query] = $(link).attr("href").split("?");
		return [path, Object.fromEntries(new URLSearchParams(query))];
	}

	// ---- 목록 ----

	QUnit.test("불러오는 중, 성공, 더 보기", async function (assert) {
		const request = await start("#/alerts");
		assert.deepEqual(request.params, { page_size: "50" }, "조건이 없으면 보내지 않는다");
		assert.equal(status(), "불러오는 중…");
		assert.equal($("#alerts-results").attr("aria-busy"), "true");
		await request.reply(200, { items: [alert(1, { title: HTML }), alert(2, { status: "closed" })], next_cursor: "c1" });
		assert.true(/^앞 2건 표시 · 더 있음 · .+ 기준 \(UTC[+-]\d\d:\d\d\)$/.test(status()), status());
		assert.deepEqual(texts($("#alerts-list a")), [HTML, "Alert 2"]);
		assert.deepEqual(texts($("#alerts-list .alert-status")), ["열림", "닫힘"]);
		assert.equal($("#app-root img").length, 0);

		button("더 보기").trigger("focus").trigger("click");
		assert.equal(document.activeElement, $("#alerts-status")[0]);
		const next = take("GET /api/v1/alerts");
		assert.deepEqual(next.params, { page_size: "50", cursor: "c1" });
		await next.reply(200, { items: [alert(3)], next_cursor: null });
		assert.true(/^Alert 3건 · /.test(status()), status());
		assert.equal($(document.activeElement).text(), "Alert 3", "이어 읽은 첫 줄로 간다");
		assert.equal(button("더 보기").length, 0);
	});

	QUnit.test("이어 읽기가 실패하면 읽은 것은 남고 같은 자리에서 다시 읽는다", async function (assert) {
		await (await start("#/alerts")).reply(200, { items: [alert(1)], next_cursor: "c1" });
		button("더 보기").trigger("click");
		await take("GET /api/v1/alerts").reply(503, DOWN);
		assert.equal($("#alerts-list li").length, 1);
		assert.true(status().includes("나머지를 읽지 못했습니다"));
		button("다시 시도").trigger("click");
		const again = take("GET /api/v1/alerts");
		assert.equal(again.params.cursor, "c1");
		await again.reply(200, { items: [alert(2)], next_cursor: null });
		assert.equal($("#alerts-list li").length, 2);
		assert.equal($("#alerts-error").children().length, 0);
	});

	QUnit.test.each("0건은 조건이 있을 때와 없을 때를 나눠 알린다", {
		"조건 없음": ["#/alerts", "만들어진 Alert가 없습니다"],
		"조건 있음": ["#/alerts?status=open", "조건에 맞는 Alert가 없습니다"],
	}, async function (assert, [hash, want]) {
		await (await start(hash)).reply(200, { items: [], next_cursor: null });
		assert.true(status().startsWith("Alert 0건"));
		assert.true($("#alerts-more .empty").text().startsWith(want));
	});

	QUnit.test("실패는 0건으로 보이지 않는다", async function (assert) {
		await (await start("#/alerts")).reply(503, DOWN);
		assert.equal(status(), "목록을 읽지 못했습니다.");
		assert.equal($("#alerts-error p").text(), DOWN.message);
		assert.equal($(".empty").length, 0);
		button("다시 시도").trigger("click");
		await take("GET /api/v1/alerts").reply(200, { items: [alert(1)], next_cursor: null });
		assert.equal($("#alerts-error").children().length, 0);
	});

	QUnit.test("폼이 목록을 만든 조건과 다르면 알리고, 되돌리거나 다시 조회하면 지운다", async function (assert) {
		const request = await start("#/alerts?status=open&rule_id=" + RULE);
		const changed = function () { return $("#alerts-form label.changed").map(function () { return $(this).children(":last").attr("id"); }).get(); };
		const $stale = $(".search-bar .stale"), $live = $("#alerts-form [role=status]");
		$("#alerts-severity").val("4").trigger("change");
		assert.deepEqual(changed(), [], "목록이 오기 전에는 비교할 것이 없다");
		await request.reply(200, { items: [alert(1)], next_cursor: null });
		assert.deepEqual(changed(), ["alerts-severity"], "기다리는 동안 고친 것은 목록이 오면 알린다");
		assert.equal($("#alerts-form label.changed").text().replace(/\s+/g, " ").trim().slice(0, 8), "심각도 · 바뀜");
		assert.equal($("#alerts-form .unapplied").length, 0, "버튼 옆에는 두지 않는다");
		assert.deepEqual([$stale.prop("hidden"), $stale.text()], [false, "바꾸기 전 조건의 결과"]);
		assert.equal($stale.attr("title"), "바꾸기 전: 상태 " + $("#alerts-status-filter option[value=open]").text() + ", 규칙 " + HTML);
		assert.equal($live.text(), "바꾼 조건을 아직 적용하지 않았습니다.");
		$("#alerts-severity").val("").trigger("change");
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [[], true, ""]);

		$("#alerts-range").val("custom").trigger("change");
		assert.deepEqual(changed(), [], "시작과 끝이 빈 직접 지정은 전체와 같은 조건이다");
		$("#alerts-from").val("2026-12-24T09:00:00").trigger("input");
		assert.deepEqual(changed(), ["alerts-range", "alerts-from"]);
		$("#alerts-range").val("").trigger("change");
		assert.deepEqual(changed(), [], "직접 지정이 아니면 시작과 끝은 조건이 아니다");

		$("#alerts-status-filter").val("").trigger("change");
		$("#alerts-rule").val("").trigger("change");
		assert.deepEqual(changed(), ["alerts-status-filter", "alerts-rule"]);
		const moved = hashChanged();
		$("#alerts-form").trigger("submit");
		await moved;
		assert.deepEqual([changed(), $stale.prop("hidden")], [["alerts-status-filter", "alerts-rule"], false], "조회하는 동안에는 그대로다");
		await take("GET /api/v1/alerts").reply(500, DOWN);
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [[], true, ""], "실패하면 지운다");
		$("#alerts-severity").val("4").trigger("change");
		assert.deepEqual([changed(), $stale.prop("hidden")], [[], true], "읽지 못하면 비교할 목록이 없다");
		$("#alerts-form").trigger("submit");
		await hashChanged();
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		$("#alerts-severity").val("").trigger("change");
		assert.equal($stale.attr("title"), "바꾸기 전: 심각도 " + $("#alerts-severity option[value=4]").text());
		$("#alerts-severity").val("4"); // 주소와 같게 두고 끝낸다.
		$("#alerts-form").trigger("submit");
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		$("#alerts-severity").val("").trigger("change");
		const cleared = hashChanged();
		$("#alerts-form").trigger("submit");
		await cleared;
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		$("#alerts-status-filter").val("open").trigger("change");
		assert.equal($stale.attr("title"), "바꾸기 전: 조건 없음");

		// 고친 채 뒤로 가면 주소로 조건이 바뀐 것이다. 기다리는 동안에도 표시가 없다.
		const back = hashChanged();
		history.back();
		await back;
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [[], true, ""]);
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		assert.deepEqual(changed(), []);
	});

	QUnit.test("규칙 목록이 늦게 오면 바꾸기 전의 조건에 적은 규칙의 이름을 고친다", async function (assert) {
		await visit("#/alerts?rule_id=" + RULE);
		const rules = take("GET /api/v1/rules");
		await take("GET /api/v1/alerts").reply(200, { items: [alert(1)], next_cursor: null });
		$("#alerts-severity").val("4").trigger("change");
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: 규칙 목록에 없는 규칙 " + RULE.slice(0, 8));
		await rules.reply(200, { items: [{ id: RULE, name: "늦게 온 이름" }] });
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: 규칙 늦게 온 이름");
		$("#alerts-severity").val("");
	});

	QUnit.test("조건이 잘못되면 서버의 이유를 보여 주고 다시 시도는 없다", async function (assert) {
		await (await start("#/alerts?severity=9")).reply(400, { code: "invalid_filter", message: "m", details: { errors: [{ field: "severity", message: HTML }] }, request_id: "r" });
		assert.equal($("#alerts-error li").text(), "severity: " + HTML);
		assert.equal(button("다시 시도").length, 0);
	});

	QUnit.test("늦게 온 앞의 목록은 새 목록을 덮지 않는다", async function (assert) {
		const first = await start("#/alerts?status=open");
		await visit("#/alerts?status=closed");
		const second = take("GET /api/v1/alerts");
		assert.true(first.aborted);
		await second.reply(200, { items: [alert(2)], next_cursor: null });
		await first.reply(200, { items: [alert(1)], next_cursor: null });
		assert.deepEqual(texts($("#alerts-list a")), ["Alert 2"]);
	});

	// ---- 조건 ----

	QUnit.test("주소의 조건을 보내고 폼에 보여 준다", async function (assert) {
		const request = await start("#/alerts?" + new URLSearchParams({ status: "open", severity: 4, rule_id: RULE, range: "24h" }));
		const { from, ...rest } = request.params;
		assert.deepEqual(rest, { status: "open", severity: "4", rule_id: RULE, page_size: "50" });
		assert.true(Math.abs(MiniSIEM.api.now() - Date.parse(from) - 24 * 3600 * 1000) < 60 * 1000);
		assert.deepEqual($("#alerts-form select").map(function () { return $(this).val(); }).get(), ["open", "4", RULE, "24h"]);
		assert.equal($("#alerts-rule :selected").text(), HTML);
		assert.notEqual($("#time-range").text(), "");
		await request.reply(200, { items: [], next_cursor: null });
	});

	QUnit.test("전체를 고르면 조건을 뺀다", async function (assert) {
		await (await start("#/alerts?status=open&severity=4&range=7d")).reply(200, { items: [], next_cursor: null });
		$("#alerts-form select").val("");
		const changed = hashChanged();
		$("#alerts-form").trigger("submit");
		await changed;
		assert.equal(location.hash, "#/alerts?");
		assert.deepEqual(take("GET /api/v1/alerts").params, { page_size: "50" });
		assert.equal($("#time-range").text(), "");
	});

	QUnit.test("직접 지정한 시각은 고치지 않으면 그대로 다시 보낸다", async function (assert) {
		const from = "2026-12-24T00:00:00.123456Z";
		assert.equal((await start("#/alerts?from=" + from)).params.from, from);
		assert.equal($("#alerts-range").val(), "custom");
		$("#alerts-to").val("2026-12-25T00:00:00");
		const changed = hashChanged();
		$("#alerts-form").trigger("submit");
		await changed;
		assert.deepEqual(take("GET /api/v1/alerts").params, { from: from, to: new Date("2026-12-25T00:00:00").toISOString(), page_size: "50" });
	});

	QUnit.test("같은 조건으로 조회하면 다시 읽고, 읽지 못한 규칙 목록도 다시 읽는다", async function (assert) {
		await visit("#/alerts?rule_id=" + RULE);
		await take("GET /api/v1/rules").reply(503, DOWN);
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		assert.false($("#alerts-rule-note").prop("hidden"));
		assert.equal($("#alerts-rule").val(), RULE, "목록에 없어도 조건은 남는다");
		$("#alerts-form").trigger("submit");
		await take("GET /api/v1/rules").reply(200, { items: [{ id: RULE, name: "이름" }] });
		assert.true($("#alerts-rule-note").prop("hidden"));
		assert.equal($("#alerts-rule :selected").text(), "이름");
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
	});

	QUnit.test("규칙 목록에 있는 이름은 다시 조회해도 남는다", async function (assert) {
		await (await start("#/alerts?rule_id=" + RULE)).reply(200, { items: [], next_cursor: null });
		await visit("#/alerts?status=open&rule_id=" + RULE);
		assert.equal($("#alerts-rule :selected").text(), HTML);
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
	});

	// 서버는 대문자 id도 받고 소문자로 응답한다.
	QUnit.test("대문자 주소의 규칙도 목록의 이름으로 보인다", async function (assert) {
		const id = "abcdef11-0000-4000-8000-000000000000";
		await visit("#/alerts?rule_id=" + id.toUpperCase());
		await take("GET /api/v1/rules").reply(200, { items: [{ id: id, name: "이름" }] });
		await take("GET /api/v1/alerts").reply(200, { items: [], next_cursor: null });
		assert.equal($("#alerts-rule :selected").text(), "이름");
		assert.equal($("#alerts-rule option").length, 2, "같은 규칙이 두 번 나오지 않는다");
	});

	QUnit.test("대문자 주소로 연 상세를 닫으면 그 줄로 focus가 간다", async function (assert) {
		await (await start("#/alerts?id=A1")).reply(200, { items: [alert(1)], next_cursor: null });
		await network.take().reply(404, DOWN);
		document.activeElement.blur();
		await visit("#/alerts");
		assert.equal($(document.activeElement).text(), "Alert 1");
	});

	QUnit.test.each("모르는 조건은 무시하지 않고 서버에 보낸다", {
		"모르는 기간": ["range=1y", { range: "1y" }],
		"모르는 이름": ["state=open", { state: "open" }],
		"기간을 두 가지로 지정": ["range=1h&from=2026-12-24T00:00:00Z", { range: "1h", from: "2026-12-24T00:00:00Z" }],
		"읽을 수 없는 시각": ["from=abc", { from: "abc" }],
		"읽을 수 없는 끝": ["from=2026-12-24T00:00:00Z&to=abc", { from: "2026-12-24T00:00:00Z", to: "abc" }],
	}, async function (assert, [query, want]) {
		const request = await start("#/alerts?" + query);
		assert.deepEqual(request.params, { ...want, page_size: "50" });
		assert.false($("#time-range").text().includes("abc"));
		await request.reply(400, { code: "invalid_filter", message: "m", details: { errors: [] }, request_id: "r" });
		assert.equal($("#time-range").text(), "", "거부된 기간은 상단에 남지 않는다");
	});

	QUnit.test("되풀이한 조건도 그대로 보낸다", async function (assert) {
		await visit("#/alerts?status=open&status=closed");
		await take("GET /api/v1/rules").reply(200, { items: [] });
		const request = network.take();
		assert.equal(request.name, "GET /api/v1/alerts?status=open&status=closed&page_size=50");
		await request.reply(200, { items: [], next_cursor: null });
	});

	QUnit.test("읽을 수 없는 날짜는 그 입력에 표시하고, 고치면 지운다", async function (assert) {
		await (await start("#/alerts")).reply(200, { items: [], next_cursor: null });
		$("#alerts-range").val("custom").trigger("change");
		const $to = $("#alerts-to");
		Object.defineProperty($to[0], "validity", { value: { badInput: true } }); // 일부만 입력한 상태. 스크립트로는 만들 수 없다.
		$("#alerts-form").trigger("submit");
		assert.equal(network.count(), 0);
		assert.equal($to.attr("aria-invalid"), "true");
		assert.true($("#" + $to.attr("aria-describedby")).text().includes("기간을 읽을 수 없음"));
		assert.equal(document.activeElement, $to[0]);
		assert.equal($("#alerts-from").attr("aria-invalid"), undefined);
		$to.trigger("input");
		assert.equal($to.attr("aria-invalid"), undefined);
		assert.equal($to.attr("aria-describedby"), undefined);
	});

	// ---- 상세 ----

	QUnit.test("상세를 열고 닫아도 목록은 다시 읽지 않고 조건은 남는다", async function (assert) {
		await (await start("#/alerts?status=open")).reply(200, { items: [alert(1)], next_cursor: null });
		const link = $("#alerts-list a").trigger("focus")[0];
		await visit(link.getAttribute("href"));
		assert.equal(location.hash, "#/alerts?status=open&id=a1");
		assert.true(drawer().open);
		await take("GET /api/v1/alerts/a1").reply(200, detail());
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		const changed = hashChanged();
		$("#alert-close").trigger("click");
		await changed;
		assert.equal(location.hash, "#/alerts?status=open");
		assert.false(drawer().open);
		assert.equal(document.activeElement, link);
	});

	QUnit.test.each("상세를 닫자마자 다른 Alert를 열면 그 상세가 남는다", {
		"닫기 버튼": function () { $("#alert-close").trigger("click"); },
		"바깥": function () { $("#alert-drawer").trigger("mousedown").trigger("click"); },
		"Escape": function () { drawer().requestClose(); }, // 브라우저가 하는 것과 같이 cancel을 거쳐 닫는다.
	}, async function (assert, dismiss) {
		await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1), alert(2)], next_cursor: null });
		const first = take("GET /api/v1/alerts/a1");
		dismiss();
		location.hash = "#/alerts?id=a2";
		// close 이벤트가 주소 변경보다 먼저 올 수도 있다. 대화상자를 바로 닫았으면 여기서 주소가 되돌아간다.
		drawer().dispatchEvent(new Event("close"));
		// 늦게 오는 close 이벤트까지 지나가게 한다.
		for (let i = 0; i < 3; i++) await new Promise(function (resolve) { requestAnimationFrame(function () { setTimeout(resolve); }); });
		assert.true(first.aborted);
		assert.equal(location.hash, "#/alerts?id=a2");
		assert.true(drawer().open);
		while (network.count()) {
			const request = network.take();
			if (!request.aborted) await request.reply(503, DOWN);
		}
	});

	QUnit.test("값과 근거를 글자 그대로 보여 주고 이벤트 하나로 가는 링크를 만든다", async function (assert) {
		await openDetail({ title: HTML, summary: HTML, group_key: 'username="' + HTML + '"' });
		assert.equal($("#alert-title").text(), HTML);
		assert.equal($("#app-root img").length, 0);
		assert.deepEqual(texts($(".evidence-message")), [HTML, "m e2"]);
		assert.deepEqual(target($(".evidence-open a")[0]), ["#/search", { q: "id=e1", from: "2026-12-24T01:04:00.500Z", to: "2026-12-24T01:04:00.501Z" }]);
		assert.equal($(".evidence summary a").length, 0, "누르는 줄 안에는 링크가 없다");
	});

	QUnit.test("상세는 상태, 사실과 근거, 담당자, 메모의 순서다", async function (assert) {
		await openDetail({ notes: [{ body: "메모", created_at: AT }] });
		assert.deepEqual($("#alert-drawer .drawer").children("[id], h3").map(function () { return this.id || $(this).text(); }).get(),
			["alert-state", "alert-body", "alert-assignee-form", "alert-assignee-status", "alert-assignee-error", "alert-notes-title", "alert-notes", "alert-note-form", "alert-note-status", "alert-note-error"]);
		assert.deepEqual(texts($("#alert-body h3")), ["관련 이벤트 검색", "근거 이벤트"]);
		const order = $("#alert-drawer").find("#alert-state .actions button, #alert-body > dl, #alert-related, .evidence, #alert-assignee, #alert-note").map(function () { return this.id || this.className || this.tagName; }).get();
		assert.deepEqual(order, ["BUTTON", "BUTTON", "DL", "alert-related", "evidence plain-list", "alert-assignee", "alert-note"], "Tab과 낭독기의 순서도 같다");
	});

	QUnit.test.each("근거는 앞의 5건만 바로 보이고 나머지는 접는다", {
		"5건": [5, null],
		"6건": [6, "나머지 1건 보기"],
		"100건": [100, "나머지 95건 보기"],
		"1,205건": [1205, "나머지 1,200건 보기"],
	}, async function (assert, [total, summary]) {
		const events = Array.from({ length: total }, function (_, i) { return event("e" + i); });
		await openDetail({}, { events: events });
		const $evidence = $("#alert-body h3:last").next();
		assert.true($evidence.text().includes("최근 " + format.count(total) + "건입니다."), "안내의 수는 전체다");
		assert.deepEqual(texts($evidence.children(".evidence").find(".evidence-message")), events.slice(0, 5).map(function (e) { return e.message; }));
		assert.equal($evidence.find(".evidence-more").length, summary ? 1 : 0);
		if (!summary) return;
		const more = $evidence.find(".evidence-more")[0];
		assert.false(more.open, "기본은 접힘");
		assert.equal($(more).children("summary").text(), summary);
		assert.deepEqual(texts($(more).find(".evidence-message")), events.slice(5).map(function (e) { return e.message; }), "순서대로 빠짐없이");
		assert.deepEqual(target($(more).find(".evidence-open a")[0])[1].q, "id=e5", "접힌 것도 이벤트 하나로 간다");

		// 펼친 것은 기억하지 않는다. 닫았다 다시 열면 접힌다.
		more.open = true;
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await take("GET /api/v1/alerts/a1").reply(200, detail({}, { events: events }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.false($("#alert-body details")[0].open);
	});

	QUnit.test("볼 수 없는 근거의 안내와 읽지 못했을 때의 id 목록은 접지 않는다", async function (assert) {
		const ids = Array.from({ length: 8 }, function (_, i) { return "e" + i; });
		await openDetail({ evidence_event_ids: ids }, { events: null, missing_event_ids: null, error: { code: "evidence_timeout", message: "m" } });
		assert.equal($("#alert-body details").length, 0);
		assert.equal($("#alert-body h3:last").next().find("li a").length, 8);
	});

	QUnit.test.each("근거를 읽지 못한 것, 지워진 것, 없는 것을 구분한다", {
		"읽지 못함": [{ events: null, missing_event_ids: null, error: { code: "evidence_timeout", message: HTML } }, HTML, 2],
		"일부가 지워짐": [{ events: [event("e1")], missing_event_ids: ["e2"] }, "근거 1건은 보관 기간(30일)이 지나 볼 수 없습니다.", 1],
		"모두 지워짐": [{ events: [], missing_event_ids: ["e1", "e2"] }, "근거 2건은 보관 기간(30일)이 지나 볼 수 없습니다.", 0],
		"없음": [{ events: [], missing_event_ids: [] }, "이 Alert에는 근거 이벤트가 없습니다.", 0],
	}, async function (assert, [evidence, want, links]) {
		await openDetail({}, evidence);
		const $evidence = $("#alert-body h3:last").next();
		assert.true($evidence.text().includes(want), $evidence.text());
		assert.equal($evidence.find(".error-box").length, evidence.error ? 1 : 0);
		assert.equal($evidence.find("li a").filter(function () { return target(this)[1].q.startsWith("id="); }).length, links, "이벤트 하나로 가는 링크");
	});

	QUnit.test("근거는 줄을 눌러 그 자리에서 펼치고, 다시 읽어도 펼친 것과 원본이 남는다", async function (assert) {
		const first = event("e1", { src_ip: "10.0.0.8", username: "kim", host: "web-01", dst_ip: "10.0.0.9", action: "failure", category: "authentication",
			process_name: "sshd", event_code: "4625", message: "긴 글 " + HTML, timestamp: "2026-12-23T14:58:00Z" }); // 한국 시각 23:58이라 앞뒤 5분이 자정을 넘는다.
		const both = { events: [first, event("e2", { timestamp: "2026-12-23T23:59:00Z" })] }; // UTC로는 이쪽이 자정을 넘는다.
		await openDetail({ event_count: 1240 }, both);
		const item = function (i) { return $("#alert-body .evidence details").eq(i); };
		assert.equal($("#alert-body .evidence details").length, 2);
		assert.false(item(0).prop("open"), "기본은 접힘");
		assert.true($("#alert-body").text().includes("최근 2건입니다. 줄을 누르면 여기서 펼칩니다. 심각도는 이벤트의 것이라 Alert의 심각도와 다를 수 있습니다."));
		assert.equal($("#alert-body > dl dt").first().text(), "Alert 심각도");

		const hash = location.hash;
		item(0).children("summary")[0].click();
		await new Promise(function (resolve) { setTimeout(resolve, 0); }); // toggle은 늦게 온다.
		assert.true(item(0).prop("open"));
		assert.equal(location.hash, hash, "주소는 그대로다");
		assert.equal(network.count(), 0, "펼칠 때는 읽지 않는다");
		assert.deepEqual(texts(item(0).find("dt")), ["src_ip", "username", "host", "dst_ip", "action", "category", "process_name", "event_code", "source_type"]);
		assert.equal(item(0).find(".evidence-full").text(), "긴 글 " + HTML);
		const links = item(0).find("a").map(function () { return [[$(this).text(), ...Object.values(target(this)[1])]]; }).get();
		assert.deepEqual(links, [
			["앞뒤 5분의 모든 이벤트", "", "2026-12-23T14:53:00.000Z", "2026-12-23T15:03:00.000Z"],
			["src_ip=10.0.0.8", "src_ip=10.0.0.8", "2026-12-23T14:28:00.000Z", "2026-12-23T15:28:00.000Z"],
			["username=kim", "username=kim", "2026-12-23T14:28:00.000Z", "2026-12-23T15:28:00.000Z"],
			["host=web-01", "host=web-01", "2026-12-23T14:28:00.000Z", "2026-12-23T15:28:00.000Z"],
			["Search에서 이 이벤트만 열기", "id=e1", "2026-12-23T14:58:00.000Z", "2026-12-23T14:58:00.001Z"]]);
		// 구간의 글: 날짜가 같으면 끝에는 시각만, 자정을 넘으면 양쪽에 날짜. 브라우저의 시간대에 따라 어느 쪽인지가 달라 둘 다 본다.
		const span = function (from, to) {
			const a = format.time(from).slice(5, 19), b = format.time(to).slice(5, 19);
			return " 조건 없음 · " + a + " ~ " + (a.slice(0, 5) === b.slice(0, 5) ? b.slice(6) : b);
		};
		const spans = [span("2026-12-23T14:53:00Z", "2026-12-23T15:03:00Z"), span("2026-12-23T23:54:00Z", "2026-12-24T00:04:00Z")];
		assert.true(item(0).text().includes(spans[0]), spans[0]);
		assert.true(item(1).text().includes(spans[1]), spans[1]);
		assert.deepEqual(spans.map(function (text) { return text.length; }).sort(), [34, 40], "한국 시각이든 UTC든 하나는 자정을 넘는다");
		// 값이 없는 이벤트는 필드와 "이 값만" 줄이 줄어든다.
		assert.deepEqual(texts(item(1).find("dt")), ["source_type"]);
		assert.equal(item(1).find(".evidence-values").length, 0);

		// 원본은 눌렀을 때만 읽는다. 읽는 중에 Alert를 다시 읽어도(상태 변경) 취소하지 않고, 펼친 것도 남는다.
		item(0).find(".evidence-raw button").trigger("click");
		const raw = take("GET /api/v1/events/e1");
		assert.equal(raw.params.timestamp, first.timestamp);
		assert.equal(item(0).find(".evidence-raw [role=status]").text(), "원본을 불러오는 중…");
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "alert_status_conflict", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		await take("GET /api/v1/alerts/a1").reply(200, detail({ status: "closed" }, both));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.false(raw.aborted, "원본 요청은 살아 있다");
		assert.deepEqual([item(0).prop("open"), item(1).prop("open")], [true, false], "다시 읽어도 펼친 채다");
		assert.equal(item(0).find(".evidence-raw [role=status]").text(), "원본을 불러오는 중…");
		await raw.reply(200, JSON.stringify({ ...first, raw: "RAW" }).replace('"RAW"', '{"n":9007199254740993}'));
		assert.equal(item(0).find(".evidence-raw pre").text(), '{\n  "n": 9007199254740993\n}', "새로 그린 본문에 넣는다");

		// 실패하면 그 자리에 오류와 다시 시도
		item(1).children("summary")[0].click();
		item(1).find(".evidence-raw button").trigger("click");
		await take("GET /api/v1/events/e2").reply(503, DOWN);
		assert.true(item(1).find(".evidence-raw .error-box strong").text().startsWith("원본을 읽지 못함"));
		item(1).find(".evidence-raw .error-box button").trigger("click");
		await take("GET /api/v1/events/e2").reply(200, JSON.stringify({ ...event("e2"), raw: { a: 1 } }));
		assert.equal(item(1).find(".evidence-raw pre").length, 1);

		// "나머지 N건" 안에서 펼친 근거가 있으면 다시 읽을 때 그 묶음도 열어 보이게 한다. 없으면 접힌다(아래).
		// 다시 읽어도 원본이 남고, 다른 Alert로 가면 잊는다.
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, { status: "investigating" }));
		await takeSummary();
		assert.equal($("#alert-body .evidence-raw pre").length, 2);
		await visit("#/alerts?id=a2");
		await take("GET /api/v1/alerts/a2").reply(200, { ...detail({}, both), id: "a2" });
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-body .evidence [open]").length + $("#alert-body .evidence-raw pre").length, 0);
		// 읽는 중에 다른 Alert로 가면 원본 요청을 취소한다.
		item(0).find(".evidence-raw button").trigger("click");
		const late = take("GET /api/v1/events/e1");
		await visit("#/alerts?id=a1");
		assert.true(late.aborted);
		await take("GET /api/v1/alerts/a1").reply(200, detail({}, both));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal(item(0).find(".evidence-raw button").text(), "원본 JSON 보기");
	});

	QUnit.test("상세의 맨 위에 상태, 담당자, 근거 수, 메모 수를 적고 누르면 그 자리로 간다", async function (assert) {
		const long = "아주긴이름".repeat(8);
		await openDetail({ assignee: long, event_count: 1240, notes: [{ body: "메모", created_at: AT }] },
			{ events: null, missing_event_ids: null, error: { code: "evidence_timeout", message: "m" } });
		const glance = function () { return texts($("#alert-glance").children()); };
		assert.deepEqual(glance(), ["열림", "담당자 " + long, "근거 2건(이벤트 1,240건 중)", "메모 1건"], "근거를 읽지 못해도 id의 수를 적는다");
		assert.equal($("#alert-state .actions").text().includes("상태"), false, "이 줄이 앞의 상태 표시를 대신한다");
		const hash = location.hash;
		for (const [i, id] of [[0, "alert-assignee-title"], [1, "alert-evidence-title"], [2, "alert-notes-title"]]) {
			$("#alert-glance button").eq(i).trigger("click");
			assert.equal(document.activeElement.id, id);
		}
		assert.equal(location.hash, hash, "주소는 그대로다");

		// 저장하면 바로 고친다. 결과를 모르는 동안에는 마지막으로 안 값이다.
		const unknown = send("assignee", "이두리");
		assert.equal(glance()[1], "담당자 " + long);
		await unknown.reply(0);
		assert.equal(glance()[1], "담당자 " + long, "결과를 모르면 그대로다");
		// 이 줄의 버튼에 focus가 있을 때 저장이 끝나 다시 그려도 focus가 그 버튼에 남는다.
		const saving = send("assignee", "");
		$("#alert-glance button").eq(2).trigger("focus");
		await saving.reply(200, alert(1, { assignee: "" }));
		assert.equal(glance()[1], "담당자 없음");
		assert.equal(document.activeElement, $("#alert-glance button")[2]);
		await send("note", "둘째").reply(201, { body: "둘째", created_at: AT });
		assert.equal(glance()[3], "메모 2건");
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, { status: "investigating" }));
		await takeSummary();
		assert.deepEqual(glance(), ["조사 중", "담당자 없음", "근거 2건(이벤트 1,240건 중)", "메모 2건"]);
		assert.false($("#alert-glance button").prop("disabled"));
	});

	QUnit.test("근거를 읽지 못하면 id로 하나씩 찾게 하고, 다시 시도하면 Alert를 다시 읽는다", async function (assert) {
		await openDetail({}, { events: null, missing_event_ids: null, error: { code: "evidence_too_large", message: "m" } });
		assert.deepEqual(target($("#alert-body li a")[1]), ["#/search", { q: "id=e2", from: "2026-12-23T01:04:00.501Z", to: "2026-12-24T01:04:00.501Z" }]);
		assert.equal(target($("#alert-related a"))[1].from, "2026-12-23T01:04:00.501Z", "근거가 있을 수 있는 구간을 모두 넣는다");
		button("다시 시도").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(200, detail());
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-body .error-box").length, 0);
	});

	QUnit.test("없는 Alert", async function (assert) {
		await (await start("#/alerts?id=a1")).reply(200, { items: [], next_cursor: null });
		await take("GET /api/v1/alerts/a1").reply(404, { code: "alert_not_found", message: "없음", details: {}, request_id: "r" });
		assert.equal($("#alert-state p").text(), "없음");
		assert.equal(button("다시 시도").length, 0);
	});

	QUnit.test("다른 Alert를 열면 늦게 온 앞의 상세를 버린다", async function (assert) {
		await (await start("#/alerts?id=a1")).reply(200, { items: [], next_cursor: null });
		const first = take("GET /api/v1/alerts/a1");
		await visit("#/alerts?id=a2");
		assert.true(first.aborted);
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", title: "둘째" }));
		await first.reply(200, detail());
		assert.equal($("#alert-title").text(), "둘째");
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
	});

	// ---- 관련 이벤트 ----

	const LONG = Array(50).fill("a").join(" ");
	const LATER = "2026-12-24T01:05:01Z";
	QUnit.test.each("관련 검색은 근거를 포함하는 조건으로만 만든다", {
		"그대로인 규칙": [{}, 200, {}, "action=failure src_ip=10.0.0.8", "규칙의 검색식과 그룹으로 찾습니다"],
		"그룹 없는 규칙": [{ group_key: "" }, 200, {}, "action=failure", "규칙의 검색식으로 찾습니다"],
		"바뀐 규칙": [{}, 200, { updated_at: LATER }, "src_ip=10.0.0.8", "규칙이 바뀌어 그룹만으로"],
		"지워진 규칙": [{}, 404, {}, "src_ip=10.0.0.8", "규칙이 지워져 그룹만으로"],
		"한도를 넘는 검색식": [{}, 200, { query: LONG }, "src_ip=10.0.0.8", "검색식이 너무 길어 그룹만으로"],
		"해시로 바뀐 그룹": [{ group_key: "username sha256:" + "0".repeat(64) }, 200, {}, null, "해시로 저장됐습니다"],
		"그룹이 없고 바뀐 규칙": [{ group_key: "" }, 200, { updated_at: LATER }, null, "검색을 만들 수 없습니다"],
		"그룹이 없고 지워진 규칙": [{ group_key: "" }, 404, {}, null, "검색을 만들 수 없습니다"],
	}, async function (assert, [fields, status, ruleFields, query, note]) {
		await openDetail(fields, {}, status, status === 200 ? rule(ruleFields) : { code: "rule_not_found", message: "m", details: {}, request_id: "" });
		const $links = $("#alert-related a");
		assert.true($("#alert-related").text().includes(note), $("#alert-related").text());
		if (query === null) return assert.equal($links.length, 0);
		// 근거 중 하나가 first_seen보다 이르다.
		assert.deepEqual(target($links), ["#/search", { q: query, from: "2026-12-24T00:59:00.000Z", to: "2026-12-24T01:04:00.501Z" }]);
	});

	QUnit.test("오래 갱신된 Alert의 구간은 검색의 최대 기간으로 자른다", async function (assert) {
		await openDetail({ first_seen: "2026-11-20T00:00:00Z" });
		assert.equal(target($("#alert-related a"))[1].from, "2026-11-24T01:04:00.501Z");
	});

	QUnit.test("규칙을 읽지 못하면 지워졌다고 하지 않고 다시 읽게 한다", async function (assert) {
		await openDetail({}, {}, 503, DOWN);
		assert.equal($("#alert-related a").length, 0);
		assert.false($("#alert-body dl").text().includes("지워진"));
		button("다시 시도").trigger("click");
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-related a").length, 1);
	});

	// ---- 상태 변경 ----

	QUnit.test.each("지금 상태에서 바꿀 수 있는 것만 보인다", {
		"열림": ["open", ["조사 중으로 변경", "닫힘으로 변경"]],
		"조사 중": ["investigating", ["닫힘으로 변경"]],
		"닫힘": ["closed", ["조사 중으로 변경"]],
	}, async function (assert, [status, want]) {
		await openDetail({ status: status });
		assert.deepEqual(texts($("#alert-state .actions button")), want);
	});

	QUnit.test("상태를 바꾸면 상세, 목록, 상단이 함께 바뀐다", async function (assert) {
		await openDetail();
		button("조사 중으로 변경").trigger("click");
		assert.true($("#alert-state .actions button").prop("disabled"), "두 번 보내지 않는다");
		const request = take("PATCH /api/v1/alerts/a1/status");
		assert.deepEqual(request.body, { status: "investigating" });
		await request.reply(200, alert(1, { status: "investigating" }));
		await takeSummary();
		assert.equal($("#alert-state b").text(), "조사 중");
		assert.deepEqual(texts($("#alerts-list .alert-status")), ["조사 중", "열림"]);
		assert.deepEqual($("#alerts-list .alert-status").map(function () { return this.className; }).get(),
			["alert-status status-investigating", "alert-status status-open"], "모양을 고르는 class도 바뀐다");
		assert.equal(document.activeElement, $("#alert-notice")[0]);
		assert.equal($(".evidence li").length, 2, "근거는 그대로다");
	});

	QUnit.test("409면 다시 읽어 지금 상태를 보여 준다", async function (assert) {
		await openDetail();
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		await take("GET /api/v1/alerts/a1").reply(200, detail({ status: "closed" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-state b").text(), "닫힘");
		assert.true($("#alert-notice").text().startsWith("상태를 바꾸지 않았습니다."));
		assert.equal($("#alerts-list .alert-status").first().text(), "닫힘");
		assert.equal($("#alerts-list .alert-status")[0].className, "alert-status status-closed");
	});

	QUnit.test("반영됐는지 모르는 실패는 다시 읽게 한다", async function (assert) {
		await openDetail();
		button("닫힘으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(503, DOWN);
		assert.equal($("#alert-state b").text(), "열림");
		assert.true($("#alert-state .error-box strong").text().startsWith("상태가 바뀌었는지 알 수 없음"));
		assert.true($("#alert-state .error-box").text().includes(DOWN.message));
		button("Alert 다시 읽기").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(200, detail({ status: "closed" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-state b").text(), "닫힘");
	});

	QUnit.test("바꾸는 중에 상세를 닫아도 요청은 취소하지 않고 결과를 목록에 알린다", async function (assert) {
		await openDetail();
		button("닫힘으로 변경").trigger("click");
		const request = take("PATCH /api/v1/alerts/a1/status");
		await visit("#/alerts");
		assert.false(request.aborted);
		await request.reply(200, alert(1, { status: "closed" }));
		await takeSummary();
		assert.equal($("#alerts-list .alert-status").first().text(), "닫힘");

		await visit("#/alerts?id=a2");
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		button("닫힘으로 변경").trigger("click");
		const failed = take("PATCH /api/v1/alerts/a2/status");
		await visit("#/alerts");
		await failed.reply(503, DOWN);
		assert.equal($("#app-reports strong").text(), "상태가 바뀌었는지 알 수 없음: Alert 1");
		$("#app-reports button").trigger("click");
	});

	// ---- 담당자와 메모 ----

	const AT = "2026-12-24T02:00:00.123456Z";
	const PLACE = { assignee: "PATCH /api/v1/alerts/a1/assignee", note: "POST /api/v1/alerts/a1/notes" };

	function type(kind, text) { return $("#alert-" + kind).trigger("focus").val(text).trigger("input"); }
	function submit(kind) { return button(kind === "note" ? "메모 저장" : "담당자 저장").trigger("click"); }
	function send(kind, text) {
		type(kind, text);
		submit(kind);
		return take(PLACE[kind]);
	}
	function notes() { return texts($("#alert-notes p")); }
	function message(kind) { return $("#alert-" + kind + "-status").text(); }
	function problem(kind) { return $("#alert-" + kind + "-error").text(); }

	async function reread(fields) {
		await take("GET /api/v1/alerts/a1").reply(200, detail(fields));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
	}

	QUnit.test("담당자와 메모를 글자 그대로, 줄바꿈까지 보여 준다", async function (assert) {
		await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, { assignee: HTML }), alert(2)], next_cursor: null });
		assert.true($("#alert-note-form, #alert-assignee-form").prop("hidden"), "읽기 전에는 쓸 수 없다");
		await reread({ assignee: HTML, notes: [{ body: "첫 줄\n  " + HTML, created_at: AT }, { body: "둘째", created_at: AT }] });
		assert.deepEqual(texts($("#alerts-list .alert-assignee")), ["담당자 " + HTML, ""]);
		assert.deepEqual(texts($("#alerts-list .alert-owner")), ["담당자 " + HTML, "담당자 없음"], "넓은 화면의 담당자 칸. 없으면 없음이라고 적는다. 열 이름이 낭독기에 숨어 있어 칸마다 담당자를 붙인다");
		assert.equal($("#alerts-list .alert-owner .visually-hidden").first().text(), "담당자 ");
		assert.deepEqual($("#alerts-list .alert-owner").map(function () { return this.className; }).get(), ["alert-owner", "alert-owner absent"]);
		assert.equal($("#alert-assigned").text(), HTML);
		assert.equal($("#alert-assignee").val(), HTML);
		assert.deepEqual(notes(), ["첫 줄\n  " + HTML, "둘째"]);
		assert.equal($("#alert-notes small").first().text(), format.time(AT));
		assert.equal($("#app-root img").length, 0);
	});

	QUnit.test("근거를 읽지 못해도 메모는 보인다", async function (assert) {
		await openDetail({ notes: [{ body: "메모", created_at: AT }] }, { events: null, missing_event_ids: null, error: { code: "evidence_failed", message: "m" } });
		assert.deepEqual(notes(), ["메모"]);
	});

	QUnit.test("담당자를 바꾸면 상세와 목록에 보이고 상태는 그대로다", async function (assert) {
		await openDetail();
		assert.equal($("#alert-assigned").text(), "(없음)");
		const request = send("assignee", " 김하나 ");
		assert.deepEqual(request.body, { assignee: " 김하나 " });
		assert.true(button("담당자 저장").prop("disabled"), "두 번 보내지 않는다");
		assert.false(button("메모 저장").prop("disabled"));
		await request.reply(200, alert(1, { assignee: "김하나", status: "closed" }));
		assert.equal($("#alert-assigned").text(), "김하나");
		assert.equal($("#alert-assignee").val(), "김하나", "서버가 저장한 값이다");
		assert.equal(message("assignee"), "담당자를 저장했습니다.");
		assert.deepEqual(texts($("#alerts-list .alert-assignee")), ["담당자 김하나", ""]);
		assert.deepEqual(texts($("#alerts-list .alert-owner")), ["담당자 김하나", "담당자 없음"]);
		assert.false(button("담당자 저장").prop("disabled"));
		await send("assignee", "").reply(200, alert(1));
		assert.equal($("#alert-assigned").text(), "(없음)");
		assert.equal($("#alerts-list .alert-assignee").text(), "");

		const late = send("assignee", "이두리");
		await visit("#/alerts");
		await late.reply(200, alert(1, { assignee: "이두리" }));
		assert.deepEqual(texts($("#alerts-list .alert-assignee")), ["담당자 이두리", ""], "저장하는 중에 닫아도 목록이 바뀐다");
	});

	QUnit.test("메모를 덧붙이고, 기다리는 동안 입력한 다음 메모는 남긴다", async function (assert) {
		await openDetail({ notes: [{ body: "앞", created_at: AT }] });
		const first = send("note", "a\nb");
		assert.deepEqual(first.body, { body: "a\nb" });
		assert.true(button("메모 저장").prop("disabled"));
		await first.reply(201, { body: "a\nb", created_at: AT });
		assert.deepEqual(notes(), ["앞", "a\nb"]);
		assert.equal($("#alert-note").val(), "");
		assert.equal(message("note"), "메모를 저장했습니다.");
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await reread({ notes: [{ body: "앞", created_at: AT }, { body: "a\nb", created_at: AT }] });
		assert.equal($("#alert-note").val(), "", "저장한 메모는 되살아나지 않는다");

		const second = send("note", "둘");
		type("note", "둘 다음");
		await second.reply(201, { body: "둘", created_at: AT });
		assert.equal($("#alert-note").val(), "둘 다음");
		assert.deepEqual(notes(), ["앞", "a\nb", "둘"]);
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await reread();
		assert.equal($("#alert-note").val(), "둘 다음", "닫았다 열어도 남는다");
		type("note", "");
	});

	QUnit.test("상태를 바꾸거나 다시 읽거나 상단이 갱신돼도 입력하던 것과 focus가 남는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		button("조사 중으로 변경").trigger("click");
		const changing = take("PATCH /api/v1/alerts/a1/status");
		type("assignee", "이두리");
		type("note", "쓰는 중");
		await changing.reply(200, alert(1, { status: "investigating" }));
		await takeSummary();
		assert.equal(document.activeElement, $("#alert-note")[0]);

		button("닫힘으로 변경").trigger("click");
		const conflict = take("PATCH /api/v1/alerts/a1/status");
		$("#alert-note").trigger("focus");
		await conflict.reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		assert.true(button("메모 저장").prop("disabled"), "다시 읽는 동안에는 보내지 않는다");
		await reread({ status: "closed", assignee: "박세나", notes: [{ body: "남의 메모", created_at: AT }] });
		tick();
		while (network.count()) await network.take().reply(503, {});
		assert.equal(document.activeElement, $("#alert-note")[0]);
		assert.equal($("#alert-note").val(), "쓰는 중");
		assert.equal($("#alert-assignee").val(), "이두리");
		assert.equal($("#alert-assigned").text(), "박세나", "지금 담당자는 따로 보인다");
		assert.deepEqual(notes(), ["남의 메모"]);
		type("note", "");
		type("assignee", "박세나"); // 고치던 담당자도 이제 Alert마다 남는다. 되돌려 치운다.
	});

	QUnit.test.each("저장됐는지 모르면 두 번 저장하지 않게 알리고 다시 읽게 한다", {
		"메모": ["note", "메모가 저장됐는지 알 수 없음: Alert 1", "두 번 남을 수 있습니다"],
		"담당자": ["assignee", "담당자가 저장됐는지 알 수 없음: Alert 1", "지금 담당자가 보입니다"],
	}, async function (assert, [kind, title, check]) {
		await openDetail();
		await send(kind, "값").reply(0);
		assert.equal($("#alert-" + kind + "-error strong").text(), title);
		assert.true(problem(kind).includes(check), problem(kind));
		assert.equal(message(kind), "");
		assert.equal($("#alert-" + kind).val(), "값");
		button("Alert 다시 읽기").trigger("click");
		await reread(kind === "note" ? { notes: [{ body: "값", created_at: AT }] } : { assignee: "값" });
		assert.equal(problem(kind), "");
		assert.deepEqual([notes(), $("#alert-assigned").text()], kind === "note" ? [["값"], "(없음)"] : [[], "값"]);
		assert.equal($("#alert-" + kind).val(), "값", "저장됐는지는 사용자가 판단한다");
		type("note", "");
	});

	QUnit.test("거부된 메모는 이유를 보여 주고 다시 읽게 하지 않는다", async function (assert) {
		await openDetail();
		await send("note", " ").reply(400, { code: "invalid_note", message: "m", details: { errors: [{ field: "body", message: HTML }] }, request_id: "r" });
		assert.equal($("#alert-note-error strong").text(), "메모를 저장하지 못함: Alert 1");
		assert.true(problem("note").includes(HTML));
		assert.equal(button("Alert 다시 읽기").length, 0);
		await send("note", "a").reply(201, { body: "a", created_at: AT });
		assert.equal(problem("note"), "", "다시 저장하면 지운다");
	});

	QUnit.test.each("저장하는 중에 떠나도 실패를 알리고 입력한 메모는 남긴다", {
		"상세를 닫음": ["#/alerts"], "다른 화면": ["#/blank"],
	}, async function (assert, [hash]) {
		await openDetail();
		const request = send("note", "잃으면 안 되는 메모");
		await visit(hash);
		assert.false(request.aborted);
		await request.reply(503, DOWN);
		const $report = $("#app-reports");
		assert.equal($report.find("strong").text(), "메모가 저장됐는지 알 수 없음: Alert 1");
		assert.true($report.text().includes("입력한 메모는 남아 있습니다"));
		assert.deepEqual(target($report.find("a")), ["#/alerts", { id: "a1" }]);
		$report.find("button").trigger("click");
		if (hash === "#/blank") await openDetail();
		else {
			await visit("#/alerts?id=a1");
			await reread();
		}
		assert.equal($("#alert-note").val(), "잃으면 안 되는 메모");
		type("note", "");
	});

	QUnit.test("저장하는 중에 닫았다 다시 열면 두 번 보내지 않고, 끝나면 다시 읽는다", async function (assert) {
		await openDetail();
		const saving = send("note", "메모");
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await reread(); // 저장이 끝나기 전에 읽은 값이라 메모가 없다.
		assert.true(button("메모 저장").prop("disabled"));
		assert.equal(message("note"), "메모를 저장하는 중…");
		await saving.reply(201, { body: "메모", created_at: AT });
		// 담당자와 메모만 다시 그린다. 규칙과 상태는 다시 읽지 않는다.
		await take("GET /api/v1/alerts/a1").reply(200, detail({ notes: [{ body: "메모", created_at: AT }] }));
		assert.deepEqual(notes(), ["메모"], "한 번만 보인다");
		assert.equal($("#alert-note").val(), "");
		assert.false(button("메모 저장").prop("disabled"));

		const failing = send("note", "실패");
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await failing.reply(503, DOWN);
		await reread();
		assert.true(problem("note").includes("저장됐는지 알 수 없음"), "다시 읽는 중에 온 실패도 그 자리에 남는다");
		type("note", "");
	});

	// ---- 저장과 상태 변경이 겹칠 때 ----

	const NOTE = { body: "메모", created_at: AT };
	const CONFLICT = { code: "invalid_transition", message: "m", details: {}, request_id: "r" };

	async function reopen(fields) {
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await reread(fields);
	}

	function change(name) {
		button(name + "으로 변경").trigger("click");
		return take("PATCH /api/v1/alerts/a1/status");
	}

	// 끝난 저장이나 상태 변경 때문에 보낸 읽기에 서버의 지금 값으로 답한다.
	async function answer(fields) {
		while (network.count()) {
			const request = network.take();
			if (request.aborted) continue;
			if (request.name === "GET /api/v1/alerts/a1") await request.reply(200, detail(fields));
			else if (request.name.startsWith("GET /api/v1/rules/")) await request.reply(200, rule());
			else await request.reply(503, {});
		}
	}

	QUnit.test("메모를 저장하는 중에 상태 변경이 409로 끝나도 그 안내가 남는다", async function (assert) {
		await openDetail();
		const saving = send("note", "메모");
		await change("닫힘").reply(409, CONFLICT);
		await answer({ status: "investigating" });
		await saving.reply(201, NOTE);
		await answer({ status: "investigating", notes: [NOTE] });
		assert.true($("#alert-notice").text().startsWith("상태를 바꾸지 않았습니다."), $("#alert-notice").text());
		assert.equal($("#alert-state b").text(), "조사 중");
		assert.deepEqual(notes(), ["메모"]);
	});

	QUnit.test("409 뒤에 다시 읽는 중에 저장이 끝나도 메모가 빠지지 않는다", async function (assert) {
		await openDetail();
		const saving = send("note", "메모");
		await change("닫힘").reply(409, CONFLICT);
		await takeSummary();
		const old = take("GET /api/v1/alerts/a1");
		await saving.reply(201, NOTE);
		await old.reply(200, detail({ status: "closed" })); // 저장되기 전의 값이다.
		await answer({ status: "closed", notes: [NOTE] });
		assert.deepEqual(notes(), ["메모"]);
		assert.true($("#alert-notice").text().startsWith("상태를 바꾸지 않았습니다."));
	});

	QUnit.test.each("닫았다 다시 열고 상태를 바꾸는 중에 앞의 저장이 끝나도 상태 변경의 결과가 상세에 보인다", {
		"성공": [200, alert(1, { status: "investigating" }), "조사 중"],
		"실패": [503, DOWN, "열림"],
	}, async function (assert, [code, body, want]) {
		await openDetail();
		const saving = send("note", "메모");
		await reopen();
		const changing = change("조사 중");
		await saving.reply(201, NOTE);
		await answer({ notes: [NOTE] });
		await changing.reply(code, body);
		await answer({ status: code === 200 ? "investigating" : "open", notes: [NOTE] });
		assert.equal($("#alert-state b").text(), want);
		assert.deepEqual(notes(), ["메모"]);
		assert.equal($("#app-reports").children().length, 0);
		if (code === 200) assert.equal($("#alert-notice").text(), "상태를 바꿨습니다.");
		else assert.true($("#alert-state .error-box").text().startsWith("상태가 바뀌었는지 알 수 없음"));
		$("#app-reports").empty();
	});

	QUnit.test.each("상태를 바꾸는 중에 Alert를 다시 읽어도 결과가 상세에 보인다", {
		"성공, 다 읽은 뒤": [200, false], "성공, 읽는 중": [200, true],
		"실패, 다 읽은 뒤": [503, false], "실패, 읽는 중": [503, true],
	}, async function (assert, [code, during]) {
		await openDetail();
		await send("note", "메모").reply(0);
		const changing = change("조사 중");
		button("Alert 다시 읽기").trigger("click");
		if (!during) {
			await reread();
			assert.true($("#alert-state .actions button").prop("disabled"), "끝나기 전에는 다시 바꾸지 못한다");
			assert.equal($("#alert-notice").text(), "상태를 바꾸는 중…");
		}
		await changing.reply(code, code === 200 ? alert(1, { status: "investigating" }) : DOWN);
		await answer({ status: code === 200 ? "investigating" : "open" });
		assert.equal($("#alert-state b").text(), code === 200 ? "조사 중" : "열림");
		assert.equal($("#app-reports").children().length, 0);
		if (code === 200) {
			assert.equal($("#alert-notice").text(), "상태를 바꿨습니다.");
		} else {
			assert.true($("#alert-state .error-box").text().startsWith("상태가 바뀌었는지 알 수 없음"));
			$("#alert-state .error-box button").trigger("click");
			await answer({ status: "investigating" });
			assert.equal($("#alert-state b").text(), "조사 중", "안내의 버튼도 동작한다");
			assert.equal($("#alert-state .error-box").length, 0);
		}
		assert.false($("#alert-state .actions button").prop("disabled"));
		$("#app-reports").empty();
		type("note", "");
	});

	QUnit.test("저장한 뒤 다시 읽지 못하면 알리고 다시 시도하게 한다", async function (assert) {
		await openDetail();
		const saving = send("note", "메모");
		await reopen();
		await saving.reply(201, NOTE);
		assert.true(button("담당자 저장").prop("disabled"), "읽는 동안에는 보내지 않는다");
		await take("GET /api/v1/alerts/a1").reply(503, DOWN);
		assert.equal($("#alert-note-error strong").text(), "저장했지만 담당자와 메모를 다시 읽지 못함");
		assert.false(button("담당자 저장").prop("disabled"));
		assert.equal($("#alert-state b").text(), "열림");
		$("#alert-note-error button").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(503, DOWN);
		assert.equal($("#alert-note-error .error-box").length, 1);
		// 다른 저장이 다시 읽으면 안내도 사라진다.
		await send("assignee", "이름").reply(200, { assignee: "이름" });
		await take("GET /api/v1/alerts/a1").reply(200, detail({ assignee: "이름", notes: [NOTE] }));
		assert.deepEqual(notes(), ["메모"]);
		assert.equal(problem("note"), "");
	});

	QUnit.test("입력란에서 누르기 시작해 바깥에서 놓으면 닫지 않는다", async function (assert) {
		await openDetail();
		type("assignee", "고치던 이름").trigger("mousedown");
		$("#alert-drawer").trigger("click"); // 브라우저는 누른 곳과 놓은 곳의 공통 조상에 click을 보낸다.
		await new Promise(function (resolve) { setTimeout(resolve); });
		assert.true(drawer().open);
		assert.equal($("#alert-assignee").val(), "고치던 이름");
		while (network.count()) await network.take().reply(503, {});
		type("assignee", "");
	});

	// 본문이 담당자와 메모의 위에 있다. 다시 읽을 때 본문을 먼저 비우면 그만큼 짧아져 스크롤이 위로 튀고, 보던 입력란이 화면 밖으로 나간다.
	function low() { // 상세가 스크롤되는 높이로 두고 메모 입력란을 아래 끝에 둔다. 그 아래에 누를 버튼과 오류 상자가 더 있다.
		$(drawer()).css({ height: "300px", overflow: "auto" });
		$("#alert-drawer header").css({ position: "sticky", top: 0 }); // app.css처럼 닫기가 늘 보여, 거기로 focus가 가도 스크롤하지 않는다.
		$("#alert-note")[0].scrollIntoView({ block: "end" });
		return place();
	}
	function place() { return Math.round($("#alert-note")[0].getBoundingClientRect().top - drawer().getBoundingClientRect().top); }
	function seen(assert, at, when) {
		assert.true(drawer().scrollTop > 0, when + ": 맨 위로 튀지 않음");
		assert.true(Math.abs(place() - at) <= 1, when + ": 메모 입력란의 자리 " + at + " → " + place());
	}
	const MANY = { events: Array.from({ length: 30 }, function (_, i) { return event("e" + i); }) };

	QUnit.test("근거를 펼치거나 원본이 늦게 와도 쓰던 메모는 남고, 쓰는 중이면 입력란이 보던 자리에 있다", async function (assert) {
		await openDetail({}, MANY);
		const item = function (i) { return $("#alert-body .evidence details").eq(i); };
		const rawOf = function (i) { return JSON.stringify({ ...event("e" + i), raw: { long: Array.from({ length: 12 }, function (_, n) { return "줄 " + n; }) } }); };
		type("note", "쓰던 메모");
		low();
		// focus는 다른 곳에 있지만 쓰던 글이 있고 입력란이 보인다. 글과 줄의 표시가 그대로다.
		$("#alert-close").trigger("focus");
		item(0).children("summary")[0].click();
		item(0).find(".evidence-raw button").trigger("click");
		await take("GET /api/v1/events/e0").reply(200, rawOf(0));
		assert.equal(item(0).find(".evidence-raw pre").length, 1);
		assert.equal($("#alert-note").val(), "쓰던 메모");
		assert.equal($("#alerts-list li").first().find(".alert-draft").text(), "저장하지 않은 메모 있음");
		assert.true(asksBeforeLeaving(), "떠날 때 묻는 것도 그대로다");

		// 메모를 쓰는 중(focus가 입력란)에 위에서 원본이 늦게 오면 입력란이 밀리지 않는다.
		item(1)[0].open = true;
		$("#alert-note").trigger("focus");
		const at = low();
		item(1).find(".evidence-raw button").trigger("click");
		const late = take("GET /api/v1/events/e1");
		assert.equal(document.activeElement.id, "alert-note");
		await late.reply(200, rawOf(1));
		assert.true(item(1).find(".evidence-raw pre").height() > 100, "입력란 위가 100px 넘게 늘었다");
		seen(assert, at, "원본이 온 뒤");
		assert.equal($("#alert-note").val(), "쓰던 메모");

		// 상세가 맨 위(scrollTop 0)에 있고 입력란이 보일 때도 밀리지 않는다.
		$(drawer()).css("height", "3000px"); // 모두 보여 스크롤이 없다.
		const tall = drawer().scrollHeight;
		$(drawer()).css("height", (place() + 60) + "px"); // 입력란까지만 보인다.
		drawer().scrollTop = 0;
		const top = place();
		assert.true(tall > drawer().clientHeight && top < drawer().clientHeight, "맨 위에서 입력란이 보인다");
		item(2).children("summary")[0].click();
		await new Promise(function (resolve) { setTimeout(resolve, 0); });
		$("#alert-note").trigger("focus");
		drawer().scrollTop = 0;
		const before = place();
		item(2).find(".evidence-raw button").trigger("click");
		await take("GET /api/v1/events/e2").reply(200, rawOf(2));
		assert.true(Math.abs(place() - before) <= 1, "맨 위에서도 입력란의 자리 " + before + " → " + place());
		type("note", "");
	});

	QUnit.test("저장 결과를 몰라 Alert를 다시 읽어도 메모 입력란이 보던 자리에 있다", async function (assert) {
		await openDetail({}, MANY);
		await send("note", "메모").reply(0);
		$("#alert-body .evidence-more")[0].open = true; // 다시 읽으면 접혀 본문이 짧아진다.
		const at = low();
		button("Alert 다시 읽기").trigger("click");
		assert.equal($("#alert-body .evidence li").length, 30, "읽는 동안 앞의 본문을 둔다");
		assert.true($("#alert-body")[0].inert, "앞의 본문은 누를 수 없다");
		seen(assert, at, "읽는 중");
		await take("GET /api/v1/alerts/a1").reply(200, detail({ group_key: "src_ip=10.0.0.9" }, MANY));
		seen(assert, at, "읽은 뒤");
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		seen(assert, at, "규칙을 읽은 뒤");
		assert.true($("#alert-body dl").text().includes("src_ip=10.0.0.9"), "새 값으로 바뀐다");
		assert.false($("#alert-body")[0].inert);
		assert.false($("#alert-body .evidence-more")[0].open);
		// 그 안의 근거를 펼쳐 두었으면 다시 읽어도 묶음이 열려 있다.
		$("#alert-body .evidence-more")[0].open = true;
		$("#alert-body .evidence-more details").first().children("summary")[0].click();
		await new Promise(function (resolve) { setTimeout(resolve, 0); });
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "alert_status_conflict", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		await take("GET /api/v1/alerts/a1").reply(200, detail({}, MANY));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.deepEqual([$("#alert-body .evidence-more")[0].open, $("#alert-body .evidence-more details").first().prop("open")], [true, true]);
		assert.equal($("#alert-note").val(), "메모");
		type("note", "");
	});

	QUnit.test("메모를 입력하는 중에 상태 변경이 409로 끝나도 입력란이 focus를 가진 채 보던 자리에 있다", async function (assert) {
		await openDetail({}, MANY);
		button("조사 중으로 변경").trigger("click");
		const request = take("PATCH /api/v1/alerts/a1/status");
		type("note", "쓰는 중").trigger("focus");
		const at = low();
		await request.reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		assert.equal($("#alert-body .evidence li").length, 30, "읽는 동안 앞의 본문을 둔다");
		seen(assert, at, "읽는 중");
		await reread({ status: "closed" });
		seen(assert, at, "읽은 뒤");
		assert.equal(document.activeElement.id, "alert-note");
		assert.equal($("#alert-note").val(), "쓰는 중");
		assert.equal($("#alert-state b").text(), "닫힘");
		type("note", "");
	});

	QUnit.test("같은 Alert를 다시 읽다 실패하면 앞의 본문을 비우고, 다른 Alert로 바꾸면 바로 비운다", async function (assert) {
		await openDetail({}, MANY);
		await send("note", "메모").reply(0);
		button("Alert 다시 읽기").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(503, DOWN);
		assert.equal($("#alert-body").children().length, 0, "읽지 못하면 앞의 값을 지금 값처럼 두지 않는다");
		assert.false($("#alert-body")[0].inert);
		assert.equal($("#alert-state .error-box").length, 1);
		assert.equal($("#alert-note").val(), "메모", "입력은 남는다");

		button("다시 시도").trigger("click");
		await reread();
		assert.equal($("#alert-body .evidence li").length, 2);
		button("조사 중으로 변경").trigger("click"); // 다시 읽는 중에 다른 Alert로 간다.
		await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		assert.equal($("#alert-body .evidence li").length, 2);
		await visit("#/alerts?id=a2");
		assert.equal($("#alert-body").children().length, 0, "다른 Alert에 앞 Alert의 본문이 남지 않는다");
		assert.false($("#alert-body")[0].inert);
		assert.true(take("GET /api/v1/alerts/a1").aborted);
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-body .evidence li").length, 2);
		await visit("#/alerts?id=a1");
		await reread();
		type("note", "");
	});

	// ---- 저장하지 않은 글 ----

	function drafted(i) { return texts($("#alerts-list li[data-id=a" + i + "] .alert-draft").filter(function () { return $(this).text(); })); }
	const UNSAVED_NOTE = "저장하지 않은 메모 있음", UNSAVED_NAME = "저장하지 않은 담당자 입력 있음";

	async function another(fields) { // 다른 Alert에 다녀온다.
		await visit("#/alerts?id=a2");
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", ...fields }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
	}

	QUnit.test("저장하지 않은 메모와 담당자 입력이 있는 Alert의 줄에 표시하고, 비우거나 되돌리거나 저장하면 지운다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		assert.deepEqual(drafted(1), []);
		type("note", "쓰던 메모");
		assert.deepEqual(drafted(1), [UNSAVED_NOTE]);
		type("assignee", "이두리");
		assert.deepEqual(drafted(1), [UNSAVED_NOTE, UNSAVED_NAME], "둘 다 있으면 둘 다 보인다");
		assert.deepEqual(drafted(2), [], "다른 줄에는 없다");
		assert.equal($("#alerts-list li[data-id=a1] .alert-assignee").text(), "담당자 김하나", "줄의 담당자는 저장된 값이다");
		type("note", "");
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "메모를 비웠다");
		type("assignee", "김하나");
		assert.deepEqual(drafted(1), [], "담당자를 되돌렸다");
		assert.false(asksBeforeLeaving());

		type("note", "메모");
		type("assignee", "이두리");
		await send("note", "메모").reply(201, { body: "메모", created_at: AT });
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "메모를 저장했다");
		await send("assignee", "이두리").reply(200, alert(1, { assignee: "이두리" }));
		assert.deepEqual(drafted(1), []);
		assert.false(asksBeforeLeaving());

		// 목록을 다시 읽어 줄을 새로 그려도, 다른 Alert를 보고 있어도 표시는 남는다.
		type("note", "다시 쓴 메모");
		await another();
		assert.deepEqual(drafted(1), [UNSAVED_NOTE]);
		await visit("#/alerts?status=open&id=a2");
		await take("GET /api/v1/alerts").reply(200, { items: [alert(1, { assignee: HTML }), alert(2)], next_cursor: null });
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.deepEqual(drafted(1), [UNSAVED_NOTE]);
		assert.equal($("#alerts-list img").length, 0);
		await visit("#/alerts?status=open&id=a1");
		await reread();
		assert.equal($("#alert-note").val(), "다시 쓴 메모");
		type("note", "");
	});

	QUnit.test.each("고치던 담당자는 Alert마다 남고, 다시 열면 되살렸다고 알리며 그사이 바뀐 저장된 값을 글로 적는다", {
		"저장된 값이 그대로": ["김하나", "저장하지 않은 담당자 입력을 되살렸습니다."],
		"다른 이름으로 바뀜": [HTML, "저장하지 않은 담당자 입력을 되살렸습니다. 그사이 다른 곳에서 담당자가 바뀌었습니다. 지금 저장된 담당자는 " + HTML + "입니다."],
		"담당자가 없어짐": ["", "저장하지 않은 담당자 입력을 되살렸습니다. 그사이 다른 곳에서 담당자가 없어졌습니다. 지금은 담당자가 없습니다."],
	}, async function (assert, [now, want]) {
		await openDetail({ assignee: "김하나" });
		type("assignee", "이두리");
		assert.equal(message("assignee"), "", "고치는 동안에는 알리지 않는다");
		await another({ assignee: "최넷" });
		assert.equal($("#alert-assignee").val(), "최넷", "다른 Alert에 섞이지 않는다");
		assert.equal(message("assignee"), "");
		assert.deepEqual([drafted(1), drafted(2)], [[UNSAVED_NAME], []]);

		await visit("#/alerts?id=a1");
		assert.equal($("#alert-assignee").val(), "이두리", "읽기 전부터 쓰던 값이다");
		await reread({ assignee: now });
		assert.equal($("#alert-assignee").val(), "이두리", "입력란은 쓰던 값");
		assert.equal($("#alert-assigned").text(), now || "(없음)", "굵은 글은 저장된 값");
		assert.equal($("#alerts-list li[data-id=a1] .alert-assignee").text(), now && "담당자 " + now);
		assert.equal(message("assignee"), want);
		assert.equal($("#app-root img").length, 0);
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);
		assert.true(asksBeforeLeaving(), "담당자 입력만 있어도 묻는다");

		// 본 뒤에 저장하면 지금처럼 덮어쓴다. 담당자 저장에는 409가 없다.
		const request = send("assignee", "이두리");
		assert.deepEqual(request.body, { assignee: "이두리" });
		await request.reply(200, alert(1, { assignee: "이두리" }));
		assert.equal(message("assignee"), "담당자를 저장했습니다.");
		assert.deepEqual(drafted(1), []);
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("그사이 다른 곳에서 같은 값으로 바뀌었으면 저장하지 않은 입력이 아니다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		type("assignee", "이두리");
		await another();
		await visit("#/alerts?id=a1");
		await reread({ assignee: "이두리" });
		assert.equal($("#alert-assignee").val(), "이두리");
		assert.equal(message("assignee"), "");
		assert.deepEqual(drafted(1), []);
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("저장하는 중에 다시 고친 담당자를 되살릴 때, 내가 저장한 값을 다른 곳에서 바뀐 것으로 알리지 않는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		const request = send("assignee", "mine1");
		type("assignee", "mine2");
		await another();
		await request.reply(200, alert(1, { assignee: "mine1" }));
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "다시 고친 값은 남는다");
		await visit("#/alerts?id=a1");
		await reread({ assignee: "mine1" });
		assert.equal($("#alert-assignee").val(), "mine2");
		assert.equal($("#alert-assigned").text(), "mine1");
		assert.equal(message("assignee"), "저장하지 않은 담당자 입력을 되살렸습니다.");

		// 그 뒤에 정말 다른 곳에서 바꾸면 알린다.
		await another();
		await visit("#/alerts?id=a1");
		await reread({ assignee: "이두리" });
		assert.equal($("#alert-assignee").val(), "mine2");
		assert.equal(message("assignee"), "저장하지 않은 담당자 입력을 되살렸습니다. 그사이 다른 곳에서 담당자가 바뀌었습니다. 지금 저장된 담당자는 이두리입니다.");
		type("assignee", "이두리");
	});

	const REJECTED = { code: "invalid_request", message: "m", details: {}, request_id: "r" };
	const RESTORED = "저장하지 않은 담당자 입력을 되살렸습니다.";

	QUnit.test.each("저장하는 중에 비우거나 앞의 값으로 되돌린 담당자 입력을 저장 성공이 덮지 않는다", { "비움": "", "되돌림": "김하나" }, async function (assert, was) {
		await openDetail({ assignee: was });
		const request = send("assignee", "이두리");
		type("assignee", was);
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "저장하는 중에는 앞의 값도 고친 것이다");
		await request.reply(200, alert(1, { assignee: "이두리" }));
		assert.equal($("#alert-assignee").val(), was, "입력란");
		assert.equal($("#alert-assigned").text(), "이두리");
		assert.equal(message("assignee"), "담당자를 저장했습니다.");
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);
		assert.true(asksBeforeLeaving());
		type("assignee", "이두리");
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("저장이 거부되면 앞의 값으로 되돌린 입력은 고친 것이 아니고, 다르게 고친 입력은 남는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		let request = send("assignee", "이두리");
		type("assignee", "김하나");
		await request.reply(400, REJECTED);
		assert.equal($("#alert-assignee").val(), "김하나");
		assert.deepEqual(drafted(1), []);
		assert.false(asksBeforeLeaving());

		request = send("assignee", "이두리");
		type("assignee", "최넷");
		await request.reply(400, REJECTED);
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);
		type("assignee", "김하나");
	});

	QUnit.test.each("결과를 모르는 저장 뒤에는 되돌린 입력을 다시 읽을 때까지 남기고, 내 저장이 들어갔으면 다른 곳에서 바뀌었다고 하지 않는다", {
		"저장됨": ["이두리", [UNSAVED_NAME], ""],
		"저장되지 않음": ["김하나", [], ""],
		"다른 곳에서 바뀜": ["최넷", [UNSAVED_NAME], ""], // 연 채 다시 읽을 때는 굵은 글만 바뀐다.
	}, async function (assert, [now, marks, told]) {
		await openDetail({ assignee: "김하나" });
		const request = send("assignee", "이두리");
		type("assignee", "김하나");
		await request.reply(0);
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "저장됐을 수 있다");
		type("assignee", "김하나 ");
		type("assignee", "김하나");
		assert.true(asksBeforeLeaving(), "다시 되돌려도 남는다");
		button("Alert 다시 읽기").trigger("click");
		await reread({ assignee: now });
		assert.equal($("#alert-assignee").val(), "김하나");
		assert.equal($("#alert-assigned").text(), now);
		assert.equal(message("assignee"), told);
		assert.deepEqual(drafted(1), marks);
		assert.equal(asksBeforeLeaving(), marks.length > 0);
		type("assignee", now);
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("앞뒤 공백만 다른 담당자는 저장된 값과 같다", async function (assert) {
		await openDetail();
		await send("assignee", " 이두리 ").reply(0);
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);
		button("Alert 다시 읽기").trigger("click");
		await reread({ assignee: "이두리" });
		assert.deepEqual(drafted(1), [], "서버는 공백을 빼고 저장한다");
		assert.false(asksBeforeLeaving());
		type("assignee", "이두리  ");
		assert.deepEqual(drafted(1), []);
		type("assignee", "이 두리");
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "안쪽 공백은 다른 값이다");
		type("assignee", "이두리");
	});

	QUnit.test("다시 여는 중에 저장이 끝나면 저장했다는 글을 되살렸다는 글로 덮지 않는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		const request = send("assignee", "mine1");
		type("assignee", "mine2");
		await visit("#/alerts");
		await visit("#/alerts?id=a1");
		await request.reply(200, alert(1, { assignee: "mine1" }));
		assert.equal(message("assignee"), "담당자를 저장했습니다.");
		// 저장하기 전에 보낸 읽기가 앞의 값을 가져온다. 그 뒤에 한 번 더 읽는다.
		const names = ["김하나", "mine1"];
		while (network.count()) {
			const next = network.take();
			if (next.name !== "GET /api/v1/alerts/a1") { await next.reply(200, rule()); continue; }
			const name = names.shift();
			await next.reply(200, detail({ assignee: name }));
			assert.equal(message("assignee"), "담당자를 저장했습니다.", name);
			assert.equal($("#alert-assignee").val(), "mine2", name);
		}
		assert.deepEqual(names, [], "저장한 뒤에 한 번 더 읽는다");
		assert.equal($("#alert-assigned").text(), "mine1");
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);
		type("assignee", "mine1");
	});

	QUnit.test("되살렸다는 글에 적은 이름이 연 채 다시 읽어 달라지면 그 글을 지운다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		type("assignee", "이두리");
		await another();
		await visit("#/alerts?id=a1");
		await reread({ assignee: "최넷" });
		assert.true(message("assignee").includes("최넷입니다."));
		const again = async function (name) {
			button("조사 중으로 변경").trigger("click"); // 409 뒤에 다시 읽는다.
			await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
			await takeSummary();
			await reread({ assignee: name });
		};
		await again("최넷");
		assert.true(message("assignee").includes("최넷입니다."), "이름이 그대로면 둔다");
		await again("박세나");
		assert.equal($("#alert-assigned").text(), "박세나");
		assert.equal(message("assignee"), "");
		assert.equal($("#alert-assignee").val(), "이두리");
		type("assignee", "박세나");
	});

	QUnit.test("일부러 비운 담당자 입력란을 저장된 이름으로 덮지 않는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		type("assignee", "");
		assert.deepEqual(drafted(1), [UNSAVED_NAME], "비운 것도 고친 것이다");
		await another();
		await visit("#/alerts?id=a1");
		await reread({ assignee: "김하나" });
		assert.equal($("#alert-assignee").val(), "", "다른 Alert에 다녀와도 비어 있다");
		assert.equal($("#alert-assigned").text(), "김하나");
		assert.equal(message("assignee"), "저장하지 않은 담당자 입력을 되살렸습니다.");

		button("조사 중으로 변경").trigger("click"); // 409 뒤에 다시 읽는다.
		await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
		await takeSummary();
		await reread({ assignee: "김하나", status: "closed" });
		assert.equal($("#alert-assignee").val(), "", "다시 읽어도 비어 있다");

		await send("note", "메모").reply(201, { body: "메모", created_at: AT }); // 메모를 저장해도
		assert.equal($("#alert-assignee").val(), "");
		assert.deepEqual(drafted(1), [UNSAVED_NAME]);

		const request = submit("assignee") && take(PLACE.assignee);
		assert.deepEqual(request.body, { assignee: "" }, "비운 채 저장하면 담당자를 없앤다");
		await request.reply(200, alert(1));
		assert.equal($("#alert-assigned").text(), "(없음)");
		assert.deepEqual(drafted(1), []);
		assert.false(asksBeforeLeaving());
	});

	QUnit.test("저장하지 않은 글이 있을 때만 떠나기 전에 묻고, 응답을 받지 못한 저장의 글도 저장하지 않은 것으로 본다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		assert.false(asksBeforeLeaving(), "쓴 글이 없으면 묻지 않는다");
		type("note", "메모");
		assert.true(asksBeforeLeaving());
		type("note", "");
		assert.false(asksBeforeLeaving());

		for (const kind of ["note", "assignee"]) {
			await send(kind, "값").reply(0);
			assert.deepEqual(drafted(1), [kind === "note" ? UNSAVED_NOTE : UNSAVED_NAME], kind);
			assert.true(asksBeforeLeaving(), kind);
			await visit("#/alerts"); // 상세를 닫아도, 다른 화면에 가도 남는다.
			assert.true(asksBeforeLeaving());
			assert.equal(drafted(1).length, 1);
			await visit("#/alerts?id=a1");
			// 담당자는 다시 읽어 저장된 값이 입력란과 같으면 지워진다. 메모는 사용자가 확인하고 비운다.
			await reread(kind === "note" ? { assignee: "김하나", notes: [{ body: "값", created_at: AT }] } : { assignee: "값" });
			assert.equal($("#alert-" + kind).val(), "값");
			assert.deepEqual(drafted(1), kind === "note" ? [UNSAVED_NOTE] : []);
			assert.equal(asksBeforeLeaving(), kind === "note");
			type("note", "");
			assert.false(asksBeforeLeaving());
		}
	});

	QUnit.test("세션이 끝난 뒤 같은 사용자가 다시 로그인하면 적용하지 않은 조건이 남고, 끊긴 조회는 주소의 조건으로 이어진다", async function (assert) {
		const request = await start("#/alerts?status=open");
		$("#alerts-severity").val("4").trigger("change");
		$("#alerts-range").val("custom").trigger("change");
		$("#alerts-from").val("2026-12-24T09:00:00").trigger("input");
		await request.reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
		assert.true($("#login-dialog")[0].open);
		$("#login-password").val("right");
		$("#login-form").trigger("submit");
		await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
		let again;
		while (network.count()) {
			const next = network.take();
			if (next.name.startsWith("GET /api/v1/alerts?")) again = next;
			else await next.reply(503, {});
		}
		assert.equal(new URLSearchParams(again.name.split("?")[1]).get("status"), "open");
		assert.false(again.name.includes("severity"), "끊긴 조회는 주소의 조건이다");
		assert.deepEqual(["status-filter", "severity", "range", "from"].map(function (id) { return $("#alerts-" + id).val(); }), ["open", "4", "custom", "2026-12-24T09:00"]);
		assert.true($(".alerts-custom").is(":visible"));
		await again.reply(200, { items: [alert(1)], next_cursor: null });
		assert.deepEqual($("#alerts-form label.changed").map(function () { return $(this).children(":last").attr("id"); }).get(), ["alerts-severity", "alerts-range", "alerts-from"]);
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: 상태 " + $("#alerts-status-filter option[value=open]").text());
	});

	QUnit.test("세션이 끝난 뒤 같은 사용자가 다시 로그인하면 쓰던 메모와 담당자 입력이 남는다", async function (assert) {
		await openDetail({ assignee: "김하나" });
		type("note", "쓰던 메모");
		type("assignee", "이두리");
		MiniSIEM.api.request("GET", "/x").catch(function () {});
		await take("GET /api/v1/x").reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
		assert.true($("#login-dialog")[0].open);
		assert.true(asksBeforeLeaving(), "로그인 창이 떠 있는 동안에도 묻는다");
		assert.deepEqual(drafted(1), [UNSAVED_NOTE, UNSAVED_NAME]);
		$("#login-password").val("right");
		$("#login-form").trigger("submit");
		await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
		assert.false($("#login-dialog")[0].open);
		while (network.count()) { // 다시 들어온 화면이 읽는 것들
			const request = network.take(), name = request.name.split("?")[0];
			if (name === "GET /api/v1/alerts") await request.reply(200, { items: [alert(1, { assignee: "김하나" }), alert(2)], next_cursor: null });
			else if (name === "GET /api/v1/alerts/a1") await request.reply(200, detail({ assignee: "김하나" }));
			else if (name === "GET /api/v1/rules/" + RULE) await request.reply(200, rule());
			else await request.reply(503, {});
		}
		assert.equal($("#alert-note").val(), "쓰던 메모");
		assert.equal($("#alert-assignee").val(), "이두리");
		assert.equal($("#alert-assigned").text(), "김하나");
		assert.deepEqual(drafted(1), [UNSAVED_NOTE, UNSAVED_NAME]);
		assert.true(asksBeforeLeaving());
		type("note", "");
		type("assignee", "김하나");
	});

	QUnit.test("상세의 상태에 목록과 같은 표시를 둔다", async function (assert) {
		await openDetail();
		assert.equal($("#alert-state b")[0].className, $("#alerts-list .alert-status")[0].className);
		assert.equal($("#alert-state b")[0].className, "alert-status status-open");
		button("조사 중으로 변경").trigger("click");
		await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, { status: "investigating" }));
		await takeSummary();
		assert.equal($("#alert-state b")[0].className, "alert-status status-investigating");
		assert.equal($("#alert-state b").text(), "조사 중");
	});

	QUnit.test("다시 읽기가 실패한 뒤 다시 시도해도 메모 입력란이 화면 안에 있다", async function (assert) {
		await openDetail({}, MANY);
		await send("note", "메모").reply(0);
		low();
		button("Alert 다시 읽기").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(503, DOWN);
		const at = place(); // 본문이 비어 상세가 짧아졌다.
		button("다시 시도").trigger("click");
		await take("GET /api/v1/alerts/a1").reply(200, detail({}, MANY));
		assert.true(Math.abs(place() - at) <= 1, "본문이 돌아와도 메모 입력란의 자리 " + at + " → " + place());
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.true(Math.abs(place() - at) <= 1, "규칙을 읽은 뒤 " + at + " → " + place());
		const box = $("#alert-note")[0].getBoundingClientRect(), view = drawer().getBoundingClientRect();
		assert.true(box.top >= view.top && box.bottom <= view.bottom, "화면 안");
		type("note", "");
	});

	QUnit.test("다른 Alert를 열면 앞의 입력과 안내가 섞이지 않는다", async function (assert) {
		await openDetail({ assignee: "김하나", notes: [{ body: "앞", created_at: AT }] });
		type("note", "첫째의 메모");
		type("assignee", "고치던 이름");
		await visit("#/alerts?id=a2");
		assert.equal($("#alert-note").val(), "");
		await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", assignee: "이두리" }));
		await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		assert.equal($("#alert-assignee").val(), "이두리");
		assert.deepEqual(notes(), []);
		await visit("#/alerts?id=a1");
		await reread({ assignee: "김하나" });
		assert.equal($("#alert-note").val(), "첫째의 메모");
		// 전에는 고치던 담당자를 버리고 저장된 이름을 넣었다. 이제 메모처럼 Alert마다 남는다.
		assert.equal($("#alert-assignee").val(), "고치던 이름");
		assert.equal($("#alert-assigned").text(), "김하나");
		type("note", "");
		type("assignee", "김하나");
	});

	// ---- 목록 옆의 상세 ----

	QUnit.module("옆 상세", function (hooks) {
		const { matchMedia } = window;
		let wide;
		hooks.beforeEach(function () {
			wide = Object.assign(new EventTarget(), { matches: true });
			window.matchMedia = function (query) { return query === "(min-width: 1280px)" ? wide : matchMedia.call(window, query); };
		});
		hooks.afterEach(function () { window.matchMedia = matchMedia; });

		function resize(matches) {
			wide.matches = matches;
			wide.dispatchEvent(new Event("change"));
		}
		async function moved(act) { // 주소가 바뀔 때까지
			const changed = hashChanged();
			act();
			await changed;
		}
		async function read(id, fields) {
			await take("GET /api/v1/alerts/" + id).reply(200, detail({ id: id, title: "Alert " + id, ...fields }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
		}
		async function three(id) {
			await (await start("#/alerts?status=open&id=" + id)).reply(200, { items: [alert(1), alert(2), alert(3)], next_cursor: null });
			await read(id);
		}
		function place() { return [$("#alert-position").text(), $("#alert-prev").prop("disabled"), $("#alert-next").prop("disabled")]; }
		function marked() { return texts($("#alerts-list li:has(> [aria-current])").map(function () { return $("<i>").text(this.dataset.id)[0]; })); }
		function link(i) { return $("#alerts-list li[data-id=a" + i + "] a"); }

		QUnit.test("1280px 이상이면 모달이 아니게 열고, 연 줄과 위치를 보이며, 앞뒤 버튼과 뒤로 가기가 주소를 따라 옮긴다", async function (assert) {
			await three("a2");
			assert.true(drawer().open);
			assert.false(drawer().matches(":modal"));
			assert.deepEqual([place(), marked()], [["2 / 3", false, false], ["a2"]]);
			assert.equal(document.activeElement.id, "alert-close", "주소로 열었다");
			assert.deepEqual([$("#alert-prev").attr("aria-label"), $("#alert-next").attr("aria-label")], ["앞 Alert", "다음 Alert"]);

			await moved(function () { $("#alert-next").trigger("focus").trigger("click"); });
			assert.equal(location.hash, "#/alerts?status=open&id=a3", "주소가 바뀐다");
			assert.deepEqual([place(), marked()], [["3 / 3", false, true], ["a3"]], "읽기 전에 옮긴다");
			assert.equal(document.activeElement.id, "alert-close", "누른 버튼을 쓸 수 없게 됐다");
			await read("a3");
			assert.equal($("#alert-title").text(), "Alert a3");
			await moved(function () { $("#alert-prev").trigger("focus").trigger("click"); });
			assert.equal(document.activeElement.id, "alert-prev", "이어서 누를 수 있다");
			await read("a2");
			await moved(function () { history.back(); });
			assert.deepEqual([place(), marked()], [["3 / 3", false, true], ["a3"]], "뒤로 가면 앞에 보던 Alert");
			await read("a3");

			// 마우스로 줄을 누르면 focus가 줄에 남고, 키보드로 열면 상세로 간다.
			link(1).trigger("focus").trigger($.Event("click", { detail: 1 }));
			await visit(link(1).attr("href"));
			assert.strictEqual(document.activeElement, link(1)[0]);
			assert.deepEqual(place(), ["1 / 3", true, false]);
			await read("a1");
			link(2).trigger("focus").trigger($.Event("click", { detail: 0 }));
			await visit(link(2).attr("href"));
			assert.equal(document.activeElement.id, "alert-close");
			await read("a2");

			// 옆 상세의 Esc는 상세와 목록 안에서 듣는다.
			$("#alerts-status-filter").trigger($.Event("keydown", { key: "Escape" }));
			assert.true(drawer().open, "필터에서는 닫지 않는다");
			link(3).trigger("focus");
			await moved(function () { link(3).trigger($.Event("keydown", { key: "Escape" })); });
			assert.false(drawer().open);
			assert.equal(location.hash, "#/alerts?status=open");
			assert.strictEqual(document.activeElement, link(2)[0], "보던 Alert의 줄");
			assert.deepEqual([place(), marked()], [["", true, true], []]);
			assert.equal(network.count(), 0, "목록을 다시 읽지 않는다");
		});

		QUnit.test("좁으면 모달로 열고, 바깥을 누르면 닫는다", async function (assert) {
			wide.matches = false;
			await three("a1");
			assert.true(drawer().matches(":modal"));
			assert.deepEqual(place(), ["1 / 3", true, false]);
			link(2).trigger($.Event("click", { detail: 1 })); // 모달 뒤의 줄은 누를 수 없지만, 눌렀다 해도 focus는 상세에 둔다.
			await visit(link(2).attr("href"));
			assert.equal(document.activeElement.id, "alert-close");
			await read("a2");
			await moved(function () { $(drawer()).trigger("mousedown").trigger("click"); });
			assert.false(drawer().open);
		});

		QUnit.test("주소로 연 Alert가 지금 목록에 없으면 위치와 앞뒤 버튼이 없고, 더 보기로 들어오면 생긴다", async function (assert) {
			await (await start("#/alerts?id=a9")).reply(200, { items: [alert(1), alert(2)], next_cursor: "c" });
			await read("a9");
			assert.deepEqual([place()[0], $("#alert-prev")[0].hidden, $("#alert-next")[0].hidden, marked()], ["", true, true, []]);
			button("더 보기").trigger("click");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(9)], next_cursor: null });
			assert.true(drawer().open, "더 보기는 상세를 닫지 않는다");
			assert.deepEqual([place(), $("#alert-prev")[0].hidden, marked()], [["3 / 3", false, true], false, ["a9"]]);
		});

		QUnit.test("폭이 1280px을 넘나들면 다시 읽지 않고 다시 열며, 쓰던 담당자와 메모와 focus가 그대로다", async function (assert) {
			await openDetail({ assignee: "김하나" });
			type("assignee", "고치던 이름");
			type("note", "쓰던 메모");
			for (const matches of [false, true]) {
				resize(matches);
				assert.true(drawer().open);
				assert.equal(drawer().matches(":modal"), !matches);
				assert.deepEqual([$("#alert-assignee").val(), $("#alert-note").val(), $("#alert-assigned").text()], ["고치던 이름", "쓰던 메모", "김하나"]);
				assert.equal(document.activeElement.id, "alert-note");
				assert.equal(location.hash, "#/alerts?id=a1");
				assert.equal(network.count(), 0);
			}
			type("assignee", "김하나");
			type("note", "");
		});

		QUnit.test("로그인을 받는 동안 폭이 바뀌면 상세를 닫고 그 위에 다시 열지 않으며, 그동안 주소가 바뀌어도 열지 않는다", async function (assert) {
			await openDetail({ assignee: "김하나" });
			type("assignee", "고치던 이름");
			type("note", "쓰던 메모");
			MiniSIEM.api.request("GET", "/x").catch(function () {});
			await take("GET /api/v1/x").reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
			assert.true($("#login-dialog")[0].open);
			assert.true(drawer().open, "폭이 그대로면 닫지 않는다");
			const entries = history.length;
			resize(false);
			assert.false(drawer().open, "로그인 창 위에 열지 않는다");
			assert.equal(location.hash, "#/alerts?", "주소에서도 뺀다");
			assert.equal(history.length, entries, "history를 쌓지 않는다");
			assert.deepEqual(drafted(1), [UNSAVED_NOTE, UNSAVED_NAME], "쓰던 글은 남는다");
			assert.true(asksBeforeLeaving());

			// 뒤로·앞으로 가기로 id가 든 주소가 와도 로그인 창 위에 열지 않는다. 좁은 폭이라 열면 모달이다.
			await visit("#/alerts?id=a2");
			assert.false(drawer().open);
			assert.equal(network.count(), 0);
			await visit("#/alerts");
			resize(true);
			assert.false(drawer().open);

			$("#login-password").val("right");
			$("#login-form").trigger("submit");
			await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
			while (network.count()) {
				const request = network.take();
				if (request.name.split("?")[0] === "GET /api/v1/alerts") await request.reply(200, { items: [alert(1, { assignee: "김하나" }), alert(2)], next_cursor: null });
				else await request.reply(503, {});
			}
			assert.false(drawer().open, "로그인한 뒤에도 닫혀 있다");
			assert.deepEqual(drafted(1), [UNSAVED_NOTE, UNSAVED_NAME]);
			await visit("#/alerts?id=a1");
			await reread({ assignee: "김하나" });
			assert.deepEqual([$("#alert-assignee").val(), $("#alert-note").val()], ["고치던 이름", "쓰던 메모"], "다시 열면 되살아난다");
			type("assignee", "김하나");
			type("note", "");
		});

		QUnit.test("조회를 누르면 조건이 같아도 목록을 다시 읽고 상세를 닫으며, 읽지 못해도 닫힌 채이고 쓰던 글은 남는다", async function (assert) {
			await openDetail();
			type("note", "쓰던 메모");
			const saving = send("assignee", "이두리");
			await moved(function () { $("#alerts-form").trigger("submit"); });
			assert.equal(location.hash, "#/alerts?");
			assert.false(drawer().open);
			await take("GET /api/v1/alerts").reply(503, DOWN);
			assert.false(drawer().open);
			assert.true(asksBeforeLeaving());
			await saving.reply(200, alert(1, { assignee: "이두리" })); // 닫은 뒤에 끝난 저장
			button("다시 시도").trigger("click");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1, { assignee: "이두리" }), alert(2)], next_cursor: null });
			assert.deepEqual(drafted(1), [UNSAVED_NOTE], "새로 그린 줄에도 표시가 있다");
			assert.equal(link(1).closest("li").find(".alert-assignee").text(), "담당자 이두리");

			$("#alerts-form").trigger("submit"); // 상세가 없을 때도 다시 읽는다. 주소는 그대로다.
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1), alert(2)], next_cursor: null });
			await visit("#/alerts?id=a1");
			await reread();
			assert.equal(network.count(), 0, "상세를 열 때는 목록을 다시 읽지 않는다");
			type("note", "");
		});

		QUnit.test("옆 상세에서 조건을 바꿔 조회하면 상세가 닫히고 새 목록 옆에 앞의 Alert가 남지 않는다", async function (assert) {
			await openDetail();
			$("#alerts-status-filter").val("closed");
			await moved(function () { $("#alerts-form").trigger("submit"); });
			assert.equal(location.hash, "#/alerts?status=closed");
			assert.false(drawer().open);
			assert.equal($("#alert-position").text(), "");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(2, { status: "closed" })], next_cursor: null });
			assert.deepEqual(marked(), []);
		});

		QUnit.test.each("상태 변경과 저장의 응답은 상세 밖으로 옮긴 focus를 가져오지 않는다", {
			"상태 변경 성공": ["조사 중으로 변경", "PATCH /api/v1/alerts/a1/status", 200],
			"상태 변경 409": ["조사 중으로 변경", "PATCH /api/v1/alerts/a1/status", 409],
			"상태 변경 실패": ["조사 중으로 변경", "PATCH /api/v1/alerts/a1/status", 503],
			"메모 저장 결과 모름": ["메모 저장", PLACE.note, 0],
		}, async function (assert, [name, place, code]) {
			await openDetail();
			for (const where of ["#alerts-severity", "#alerts-list li[data-id=a2] a"]) {
				if (name === "메모 저장") type("note", "메모");
				button(name).trigger("focus").trigger("click");
				$(where).trigger("focus");
				await take(place).reply(code, code === 200 ? alert(1, { status: "open" }) : code === 409 ? { code: "invalid_transition", message: "m", details: {}, request_id: "r" } : DOWN);
				if (place.endsWith("/status") && code !== 503) await takeSummary();
				if (code === 409) await reread();
				assert.strictEqual(document.activeElement, $(where)[0], where);
				if (code === 503) $("#alert-state .error-box").remove();
			}
			// 상세 안에 있던 focus는 지금처럼 결과로 옮긴다.
			if (code === 200) {
				button(name).trigger("focus").trigger("click");
				await take(place).reply(200, alert(1, { status: "open" }));
				await takeSummary();
				assert.equal(document.activeElement.id, "alert-notice");
			}
			type("note", "");
		});

		QUnit.test("연 줄을 마우스로 다시 누른 뒤 닫고 키보드로 열면 focus가 상세로 간다", async function (assert) {
			await three("a1");
			link(1).trigger("focus").trigger($.Event("click", { detail: 1 })); // 이미 열려 있어 주소가 바뀌지 않는다.
			await moved(function () { link(1).trigger($.Event("keydown", { key: "Escape" })); });
			assert.false(drawer().open);
			link(1).trigger($.Event("click", { detail: 0 }));
			await visit(link(1).attr("href"));
			assert.equal(document.activeElement.id, "alert-close");
			await read("a1");
		});

		QUnit.test("로그인을 받는 동안 다른 화면의 주소로 가 있으면 상세를 닫을 때 그 주소를 건드리지 않는다", async function (assert) {
			await openDetail();
			MiniSIEM.api.request("GET", "/x").catch(function () {});
			await take("GET /api/v1/x").reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
			await visit("#/rules");
			resize(false);
			assert.false(drawer().open);
			assert.equal(location.hash, "#/rules");
			await visit("#/alerts?id=A1"); // 주소의 id는 대문자일 수도 있다. 닫은 뒤라 뺄 것이 없다.
			assert.equal(location.hash, "#/alerts?id=A1");
			await visit("#/alerts");
			$("#login-password").val("right");
			$("#login-form").trigger("submit");
			await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
			while (network.count()) {
				const request = network.take();
				if (request.name.split("?")[0] === "GET /api/v1/alerts") await request.reply(200, { items: [alert(1), alert(2)], next_cursor: null });
				else await request.reply(503, {});
			}
			assert.false(drawer().open);
		});

		QUnit.test("상세 안의 링크로 조건을 바꾸면 focus가 사라지지 않고 목록의 상태 글로 간다", async function (assert) {
			await openDetail();
			const $link = $("#alert-body a").filter(function () { return $(this).text() === "이 규칙의 Alert"; }).trigger("focus");
			await visit($link.attr("href"));
			assert.false(drawer().open);
			assert.equal(document.activeElement.id, "alerts-status", "목록은 읽는 중이라 누를 수 없다");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1)], next_cursor: null });
		});

		QUnit.test("위치 글은 값이 바뀔 때만 다시 넣는다", async function (assert) {
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1), alert(2)], next_cursor: "c" });
			await read("a1");
			const text = $("#alert-position")[0].firstChild;
			let changes = 0;
			const seen = new MutationObserver(function (records) { changes += records.length; });
			seen.observe($("#alert-position")[0], { childList: true, characterData: true, subtree: true });
			MiniSIEM.go("alerts", { id: "a1" }); // 같은 주소: 목록과 상세를 다시 읽는다.
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1), alert(2)], next_cursor: "c" });
			await read("a1");
			seen.takeRecords();
			assert.strictEqual($("#alert-position")[0].firstChild, text, "같은 글자");
			assert.equal(changes, 0);
			button("더 보기").trigger("click");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(3)], next_cursor: null });
			assert.equal($("#alert-position").text(), "1 / 3");
			seen.disconnect();
		});

		const EXPIRED = { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" };
		async function signIn(items) {
			$("#login-password").val("right");
			$("#login-form").trigger("submit");
			await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
			while (network.count()) {
				const request = network.take(), name = request.name.split("?")[0];
				if (name === "GET /api/v1/alerts") await request.reply(200, { items: items || [alert(1), alert(2)], next_cursor: null });
				else if (name === "GET /api/v1/alerts/a1") await request.reply(200, detail());
				else if (name === "GET /api/v1/rules/" + RULE) await request.reply(200, rule());
				else await request.reply(503, {});
			}
		}

		QUnit.test("상태 변경이 401로 끝나고 다시 로그인하면 focus가 사라지지 않고 상세의 닫기로 간다", async function (assert) {
			await openDetail();
			button("조사 중으로 변경").trigger("focus").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(401, EXPIRED);
			assert.true($("#login-dialog")[0].open);
			assert.true($("#login-dialog")[0].contains(document.activeElement), "로그인하는 동안에는 가져오지 않는다");
			const closed = new Promise(function (resolve) { $("#login-dialog").one("close", function () { setTimeout(resolve); }); }); // close 이벤트는 닫힌 뒤에 온다.
			await signIn();
			await closed;
			assert.equal(document.activeElement.id, "alert-close", "같은 주소로 다시 읽으면서 옮긴다");
		});

		QUnit.test("로그인을 받는 동안 주소의 조건이 바뀌어 있으면 상세를 닫을 때 id만 뺀다", async function (assert) {
			await openDetail();
			MiniSIEM.api.request("GET", "/x").catch(function () {});
			await take("GET /api/v1/x").reply(401, EXPIRED);
			await visit("#/alerts?status=open&id=a1");
			resize(false);
			assert.false(drawer().open);
			assert.equal(location.hash, "#/alerts?status=open", "지금 주소의 조건은 둔다");
			await signIn();
			assert.false(drawer().open);
			assert.equal($("#alerts-status-filter").val(), "open");
		});

		QUnit.test("같은 Alert를 다시 읽는 동안에는 제목을 두고, 다른 Alert를 열 때는 비운다", async function (assert) {
			await openDetail();
			await send("note", "메모").reply(0);
			button("Alert 다시 읽기").trigger("click");
			assert.equal($("#alert-title").text(), "Alert 1");
			await reread();
			await visit("#/alerts?id=a2");
			assert.equal($("#alert-title").text(), "Alert 상세");
			assert.equal(drawer().scrollTop, 0);
			await read("a2");
			await visit("#/alerts?id=a1");
			await reread();
			type("note", "");
		});
	});

	// ---- 묶음 Alert (규칙에 하나) ----

	QUnit.module("묶음 Alert", function () {
		function group(i, fields) {
			return { group_key: "src_ip=10.0.0." + i, first_seen: "2026-12-24T01:00:00Z", last_seen: "2026-12-24T01:04:00Z", event_count: i, distinct_count: 0, added_at: "2026-12-24T01:05:0" + (i % 10) + "Z", ...fields };
		}
		// 서버가 주는 순서는 최근에 더해진 순이다. 앞의 것이 새 그룹이다.
		function groups(n) { return Array.from({ length: n }, function (_, i) { return group(n - i); }); }
		function rolled(n, confirmed, fields) {
			return { group_key: "src_ip", title: "묶음: src_ip " + n + "개", group_count: n, confirmed_group_count: confirmed, event_count: 155, status: "investigating", ...fields };
		}
		async function openRolled(n, confirmed, fields, ruleBody, hash) {
			const summary = rolled(n, confirmed, fields);
			await (await start(hash || "#/alerts?id=a1")).reply(200, { items: [alert(1, summary), alert(2)], next_cursor: null, ...(hash ? { group: "src_ip=10.0.0.3" } : {}) });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: groups(n) }));
			await take("GET /api/v1/rules/" + RULE).reply(ruleBody === null ? 404 : 200, ruleBody || rule());
		}
		function keys() { return texts($("#alert-groups-list .groups > li:not(.groups-mark) .group-top > .mono")); }
		function news() { return $("#alert-groups-list li.new").length; }
		function row() { return texts($("#alerts-list li").first().children(":visible, .alert-sub").filter(".number, a").add($("#alerts-list li").first().find(".alert-new, .alert-match"))); }
		const NOT_FOUND = { code: "alert_not_found", message: "m", details: {}, request_id: "r" };

		QUnit.test("목록은 이벤트 수 대신 그룹 수를 적고, 확인한 뒤에 더해진 그룹을 글로 알린다", async function (assert) {
			await (await start("#/alerts")).reply(200, { items: [
				alert(1, rolled(17, 9)), alert(2, rolled(1, 0, { title: "묶음: src_ip=10.0.0.1" })), alert(3, rolled(5, 5)), alert(4)], next_cursor: null });
			const cells = function (i) { const $row = $("#alerts-list li").eq(i); return [$row.children(".number").text(), $row.find(".alert-new").text(), $row.find(".alert-match").text()]; };
			assert.deepEqual(cells(0), ["그룹 17개", "＋ 새 그룹 8개", ""]);
			assert.deepEqual(cells(1), ["그룹 1개", "", ""], "아직 아무도 확인하지 않았으면(0) 새 그룹이라 하지 않는다. 그룹이 하나여도 그룹 수를 적는다");
			assert.deepEqual(cells(2), ["그룹 5개", "", ""]);
			assert.deepEqual(cells(3), ["이벤트 7건", "", ""], "보통 Alert는 지금과 같다");
		});

		// 폼에 그룹을 적어 조회한다. 화면이 거르면 요청이 없고(null), 아니면 목록 요청을 돌려준다.
		const BAD = { code: "invalid_request", message: "m", request_id: "r", details: { errors: [{ field: "group", message: "서버의 까닭 " + HTML }] } };
		async function search(group) {
			const before = location.hash;
			$("#alerts-group").val(group).trigger("input");
			$("#alerts-form").trigger("submit");
			if (location.hash === before && !network.count()) return null;
			if (location.hash !== before) await hashChanged();
			return take("GET /api/v1/alerts");
		}
		// 줄의 실제 주소로 연다.
		async function openRow(i) {
			await visit($("#alerts-list a").eq(i || 0).attr("href"));
			return take("GET /api/v1/alerts/" + $("#alerts-list li").eq(i || 0).attr("data-id"));
		}

		QUnit.test("그룹으로 찾으면 값을 그대로 보내고, 요약과 묶음 Alert의 줄에 서버가 돌려준 값을 적는다", async function (assert) {
			await (await start("#/alerts")).reply(200, { items: [alert(1)], next_cursor: null });
			const request = await search("username=alice");
			assert.equal(request.params.group, "username=alice", "화면은 값을 고치지 않는다");
			await request.reply(200, { items: [alert(1, rolled(17, 9)), alert(2, { group_key: 'username="alice"' })], next_cursor: null, group: 'username="alice"' });
			assert.true(status().startsWith('Alert 2건 · 그룹 username="alice" · '));
			assert.deepEqual(texts($("#alerts-list .alert-match")), ['username="alice" 포함', ""], "제목에 값이 없는 묶음 Alert에만 적는다");
			assert.equal($("#alerts-group").val(), "username=alice");
			assert.equal(new URLSearchParams(location.hash.split("?")[1]).get("group"), "username=alice", "주소에 남는다");
			$("#alerts-severity").val("4").trigger("change");
			$("#alerts-form").trigger("submit");
			await hashChanged();
			const again = take("GET /api/v1/alerts");
			assert.deepEqual([again.params.group, again.params.severity, again.params.page_size], ["username=alice", "4", "50"]);
			await again.reply(200, { items: [], next_cursor: null, group: 'username="alice"' });
		});

		QUnit.test("틀린 그룹 조건은 입력란의 오류만 보이고 주소, 목록, 상태 글, 기간, 더 보기를 건드리지 않는다", async function (assert) {
			const from = "2026-12-01T00:00:00Z";
			await (await start("#/alerts?from=" + encodeURIComponent(from))).reply(200, { items: [alert(1, rolled(12, 0)), alert(2)], next_cursor: "c" });
			const before = [location.hash, status(), $("#time-range").text(), $("#alerts-list li").length, $("#alerts-list a").first().attr("href")];
			$("#alerts-range").val("").trigger("change"); // 기간도 바꿔 조회했다.
			assert.equal(await search("203.0.113.5"), null, "보내지 않는다");
			assert.deepEqual([location.hash, status(), $("#time-range").text(), $("#alerts-list li").length, $("#alerts-list a").first().attr("href")], before);
			assert.false($("#alerts-results").prop("inert"));
			assert.equal($("#alerts-group-error").text(), "그룹: 조회하지 않았습니다 필드=값 하나로 적으세요. 예: src_ip=203.0.113.5. 필드 이름은 소문자이고 값이 비면 안 되며, 묶을 수 있는 필드만 됩니다.", "서버의 까닭(영어)은 적지 않는다");
			assert.deepEqual([$("#alerts-group").attr("aria-invalid"), $("#alerts-group").attr("aria-describedby"), document.activeElement.id], ["true", "alerts-group-hint alerts-group-error", "alerts-group"]);
			assert.equal($("#alerts-error").children().length, 0, "목록의 오류 상자는 쓰지 않는다");
			assert.deepEqual([$("#alerts-group").val(), $("#alerts-range").val()], ["203.0.113.5", ""], "적은 값은 고칠 수 있게 남는다");
			assert.equal(network.count(), 0);

			// 남은 목록의 줄을 그 줄의 주소로 열어도 목록을 다시 읽지 않고 폼도 그대로다.
			await (await openRow()).reply(200, detail({ ...rolled(12, 0), groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([network.count(), $("#alerts-group").val(), keys().length, status()], [0, "203.0.113.5", 10, before[1]]);
			$("#alert-close").trigger("click");
			await hashChanged();
			assert.equal(location.hash, before[0]);

			// 더 보기는 화면의 목록을 읽은 조건으로 잇고, 붙은 줄의 주소도 같다. 오류는 폼이 틀린 채라 남는다.
			button("더 보기").trigger("click");
			const more = take("GET /api/v1/alerts");
			assert.deepEqual([more.params.group, more.params.from, more.params.cursor], [undefined, from, "c"]);
			await more.reply(200, { items: [alert(3)], next_cursor: null });
			assert.equal($("#alerts-list a").last().attr("href"), before[0] + "&id=a3");
			assert.deepEqual([$("#alerts-group").attr("aria-invalid"), $("#alerts-group-error").text() !== ""], ["true", true]);

			// 고쳐서 조회하면 적어 둔 다른 조건(기간 없음)과 함께 간다.
			const fixed = await search("src_ip=203.0.113.5");
			assert.deepEqual([fixed.params.group, fixed.params.from, $("#alerts-group").attr("aria-invalid"), $("#alerts-group-error").text()], ["src_ip=203.0.113.5", undefined, undefined, ""]);
			await fixed.reply(200, { items: [], next_cursor: null, group: "src_ip=203.0.113.5" });
		});

		QUnit.test.each("그룹 조건이 거부된 뒤 그룹만 고쳐 조회하면 직접 지정한 기간을 그대로 보낸다", {
			"앞이 직접 지정": "#/alerts?from=2026-11-01T00:00:00Z&to=2026-11-02T00:00:00Z",
			"앞에 기간 없음": "#/alerts",
			"앞이 최근 1시간": "#/alerts?range=1h",
		}, async function (assert, hash) {
			await (await start(hash)).reply(200, { items: [alert(1)], next_cursor: null });
			$("#alerts-range").val("custom").trigger("change");
			$("#alerts-from").val("2026-12-01T00:00:00").trigger("input");
			$("#alerts-to").val("2026-12-02T00:00:00").trigger("input");
			const want = ["2026-12-01T00:00:00", "2026-12-02T00:00:00"].map(function (text) { return new Date(text).toISOString(); });
			const typed = [$("#alerts-from").val(), $("#alerts-to").val()];
			assert.equal(await search("203.0.113.5"), null);
			assert.deepEqual([$("#alerts-from").val(), $("#alerts-to").val(), location.hash], [...typed, hash], "폼에는 적은 기간이 남고 주소는 그대로다");
			const second = await search("src_ip=203.0.113.5");
			assert.deepEqual([second.params.from, second.params.to, second.params.group], [...want, "src_ip=203.0.113.5"], "앞 목록의 기간으로 바뀌지 않는다");
			await second.reply(200, { items: [], next_cursor: null });
		});

		QUnit.test("서버가 받는 그룹 조건은 화면이 막지 않고, 틀림없이 거부될 것만 그 자리에서 거른다", async function (assert) {
			await (await start("#/alerts")).reply(200, { items: [alert(1)], next_cursor: null });
			// 서버의 TestAlertGroupFilter가 받는 값들이다.
			const long = "긴".repeat(500);
			for (const group of ["src_ip=10.0.0.1", 'src_ip="::ffff:10.0.0.1"', "severity=3", "username=alice", 'username="alice"', " ( username = alice ) ", 'username="ws 13"',
				"attributes.k=22", 'attributes.k="a\\\\b"', 'username="' + '\\"'.repeat(1020) + '"', "attributes.k=" + long, "attributes.k=" + long + "x", 'username=""', "username=a=b"]) {
				const request = await search(group);
				assert.equal(request && request.params.group, group, group.slice(0, 40));
				await request.reply(200, { items: [alert(1)], next_cursor: null });
			}
			const hash = location.hash;
			for (const group of ["203.0.113.5", "=x", "username=", "username= ", "( username = )", "nofield=1", "USERNAME=alice", "username!=alice", "attributes.=1"]) {
				assert.equal(await search(group), null, group);
				assert.deepEqual([location.hash, $("#alerts-group").attr("aria-invalid"), document.activeElement.id, $("#alerts-list li").length], [hash, "true", "alerts-group", 1], group);
			}
		});

		QUnit.test("조회는 그 자리에서 끝난다: 기다리는 단계가 없어, 목록을 읽는 사이 고친 조건과 치던 글, 뒤로 간 주소를 늦은 답이 덮지 않는다", async function (assert) {
			await (await start("#/alerts?severity=4")).reply(200, { items: [alert(1), alert(2)], next_cursor: null });
			$("#alerts-group").val("src_ip=1.1.1.1").trigger("input");
			$("#alerts-form").trigger("submit");
			assert.equal(new URLSearchParams(location.hash.split("?")[1]).get("group"), "src_ip=1.1.1.1", "주소는 누른 그 자리에서 바뀐다");
			await hashChanged();
			const list = take("GET /api/v1/alerts");
			assert.deepEqual([network.count(), status(), $("#alerts-results").attr("aria-busy")], [0, "불러오는 중…", "true"], "요청은 하나이고 조회 중인 것이 보인다");
			// 답을 기다리며 다른 조건을 고치고 그룹에 이어 친다.
			$("#alerts-severity").val("3").trigger("change");
			$("#alerts-status-filter").val("open").trigger("change");
			$("#alerts-group").trigger("focus").val("src_ip=1.1.1.123").trigger("input");
			await list.reply(200, { items: [alert(1)], next_cursor: null, group: "src_ip=1.1.1.1" });
			assert.deepEqual([$("#alerts-severity").val(), $("#alerts-status-filter").val(), $("#alerts-group").val(), document.activeElement.id], ["3", "open", "src_ip=1.1.1.123", "alerts-group"]);
			assert.equal(new URLSearchParams(location.hash.split("?")[1]).get("severity"), "4", "주소는 조회한 조건이다");
			// 조회한 뒤 답이 오기 전에 뒤로 간다. 늦은 답은 버린다.
			$("#alerts-form").trigger("submit");
			await hashChanged();
			const late = take("GET /api/v1/alerts");
			const changed = hashChanged();
			history.back();
			await changed;
			const back = take("GET /api/v1/alerts");
			assert.true(late.aborted);
			await late.reply(200, { items: [], next_cursor: null });
			assert.equal(status(), "불러오는 중…");
			await back.reply(200, { items: [alert(1)], next_cursor: null, group: "src_ip=1.1.1.1" });
			assert.deepEqual([new URLSearchParams(location.hash.split("?")[1]).get("group"), $("#alerts-list li").length, $("#alerts-group").val()], ["src_ip=1.1.1.1", 1, "src_ip=1.1.1.1"]);
			// 틀린 값은 그 자리에서 걸러진다. 고쳐 쓰면 오류가 그사이 다시 나타나지 않는다.
			assert.equal(await search("1.2.3.4"), null);
			$("#alerts-group").val("src_ip=1.2.3.4").trigger("input");
			await new Promise(function (resolve) { setTimeout(resolve); });
			assert.equal($("#alerts-group").val(), "src_ip=1.2.3.4");
			$("#alerts-group").val("").trigger("input");
		});

		QUnit.test("그룹과 다른 조건이 함께 틀리면 둘 다 보이고, 답을 기다리는 사이 고친 그룹 값에는 오류를 붙이지 않는다", async function (assert) {
			const both = { ...BAD, details: { errors: [{ field: "group", message: "g" }, { field: "from", message: "기간의 까닭" }] } };
			await (await start("#/alerts?group=username%3Da+b&range=1h")).reply(400, both);
			assert.deepEqual([status(), $("#alerts-group").attr("aria-invalid"), $("#alerts-group-error").text() !== "", texts($("#alerts-error li"))], ["조회하지 않았습니다.", "true", true, ["from: 기간의 까닭"]]);
			await visit("#/alerts");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1)], next_cursor: null });
			const request = await search("username=a b");
			$("#alerts-group").val("username=ab").trigger("input");
			await request.reply(400, BAD);
			assert.deepEqual([status(), $("#alerts-group").attr("aria-invalid"), $("#alerts-group-error").text(), $("#alerts-group").val()], ["조회하지 않았습니다.", undefined, "", "username=ab"]);
			$("#alerts-group").val("").trigger("input");
		});

		QUnit.test("화면이 거르지 못한 틀린 그룹 조건은 주소로 온 것과 같다: 조회하지 않았다고 하고 입력란의 오류만 보인다", async function (assert) {
			await (await start("#/alerts")).reply(200, { items: [alert(1), alert(2)], next_cursor: "c" });
			await (await search("username=a b")).reply(400, BAD);
			assert.deepEqual([status(), $("#alerts-list li").length, $("#alerts-more").children().length, $("#alerts-error").children().length], ["조회하지 않았습니다.", 0, 0, 0], "앞의 목록은 남기지 않는다");
			assert.equal($("#alerts-group-error").text(), "그룹: 조회하지 않았습니다 필드=값 하나로 적으세요. 예: src_ip=203.0.113.5. 필드 이름은 소문자이고 값이 비면 안 되며, 묶을 수 있는 필드만 됩니다.", "서버의 까닭(영어)은 적지 않는다");
			assert.deepEqual([$("#alerts-group-error img").length, $("#alerts-group").attr("aria-invalid"), $("#alerts-group").val()], [0, "true", "username=a b"]);
			assert.false($("#alerts-results").prop("inert"));
		});

		QUnit.test("주소로 바로 온 틀린 그룹 조건은 조회하지 않았다고 하고 입력란의 오류로 보이며, 다른 조건의 400은 지금과 같다", async function (assert) {
			await (await start("#/alerts?group=203.0.113.5&range=1h")).reply(400, BAD);
			assert.deepEqual([status(), $("#alerts-list li").length, $("#alerts-more").children().length, $("#time-range").text(), $("#alerts-error").children().length],
				["조회하지 않았습니다.", 0, 0, "", 0], "0건의 안내도, 조회하지 않은 기간도 없다");
			assert.deepEqual([$("#alerts-group").attr("aria-invalid"), $("#alerts-group-error").text() !== "", $("#alerts-group").val()], ["true", true, "203.0.113.5"]);
			assert.false($("#alerts-results").prop("inert"));
			// 같은 값으로 다시 조회하면 이번에는 화면이 거른다. 화면은 그대로다.
			$("#alerts-form").trigger("submit");
			assert.deepEqual([network.count(), status()], [0, "조회하지 않았습니다."]);
			await visit("#/alerts?status=x");
			assert.deepEqual([$("#alerts-group-error").text(), $("#alerts-group").attr("aria-invalid")], ["", undefined]);
			await take("GET /api/v1/alerts").reply(400, { code: "invalid_request", message: "m", request_id: "r", details: { errors: [{ field: "status", message: "x" }] } });
			assert.deepEqual([$("#alerts-list li").length, status(), $("#alerts-error .error-box").length], [0, "목록을 읽지 못했습니다.", 1]);
		});

		QUnit.test("상세는 그룹을 최근에 더해진 순으로 10개 보이고, 묶음의 뜻과 합의 뜻을 적는다", async function (assert) {
			await openRolled(17, 0);
			assert.deepEqual(texts($("#alert-body > dl > dt")), ["Alert 심각도", "규칙", "단위", "최초 탐지", "최근 탐지", "그룹별 최근 건수의 합", "만든 시각"]);
			assert.true($("#alert-body > dl").text().includes("규칙에 하나 · src_ip 값마다 센 그룹을 이 Alert에 모았습니다"));
			assert.true($("#alert-sum").text().startsWith("155건 · 그룹마다 마지막으로 센 수를 더한 값입니다."));
			assert.deepEqual(texts($("#alert-body h3")), ["그룹 · src_ip 17개", "관련 이벤트 검색", "근거 이벤트"]);
			assert.deepEqual(keys(), groups(17).slice(0, 10).map(function (g) { return g.group_key; }));
			assert.equal(news(), 0, "확인한 적이 없으면 새 그룹 표시가 없다");
			assert.equal($(".groups-mark, #alert-confirm, .groups-new").length, 0);
			assert.equal($("#alert-groups-foot").text(), "17개 중 최근에 더해진 10개 · 모두 보기 (17개)");
			assert.true($("#alert-groups-note").text().startsWith("상태를 바꾸면 이 Alert의 그룹 17개를 확인한 것으로 남깁니다."));
			assert.equal($("#alert-glance").text(), "조사 중담당자 없음그룹 17개근거 2건메모 0건", "합은 근거와 견줄 수가 아니라 적지 않는다");
			const $first = $("#alert-groups-list li").first();
			assert.equal($first.find(".number").text(), "이벤트 17건");
			assert.equal($first.find(".group-times").text(), format.time("2026-12-24T01:00:00Z").slice(0, 19) + " ~ " + format.time("2026-12-24T01:04:00Z").slice(11, 19) + " · " + format.time("2026-12-24T01:05:07Z").slice(11, 19) + "에 더해짐");
			// 모두 보기는 키보드로 닿는 스크롤 상자다.
			button("모두 보기 (17개)").trigger("click");
			assert.equal(keys().length, 17);
			assert.deepEqual([$("#alert-groups-list ul").attr("tabindex"), $("#alert-groups-list ul").attr("aria-label")], ["0", "그룹 목록"]);
			assert.equal(document.activeElement, button("줄여 보기")[0]);
			$("#alert-groups-order").val("events").trigger("change");
			assert.equal(keys().length, 17, "순서를 바꿔도 모두 보기가 풀리지 않는다");
			$("#alert-groups-order").val("added").trigger("change");
			button("줄여 보기").trigger("click");
			assert.equal(keys().length, 10);
		});

		QUnit.test("관련 이벤트 검색은 묶음 Alert의 group_key(필드 이름)를 검색식에 더하지 않고, 그룹의 값이 그 그룹만 찾는다", async function (assert) {
			await openRolled(3, 0);
			const [, all] = target($("#alert-related a"));
			assert.equal(all.q, "action=failure", "규칙의 검색식만. src_ip를 더하면 틀린 조건이 된다");
			assert.equal($("#alert-related p").first().text(), "action=failure · 모든 그룹");
			assert.true($("#alert-related .note").text().includes("그룹 하나만 보려면 위의 그룹에서 값을 누르세요."));
			const [path, one] = target($("#alert-groups-list a").first());
			assert.deepEqual([path, one.q, one.from, one.to], ["#/search", "action=failure src_ip=10.0.0.3", "2026-12-24T01:00:00.000Z", "2026-12-24T01:04:00.001Z"]);
			assert.true($("#alert-evidence-title").next().text().includes("그룹마다 돌아가며 2건 골랐습니다."));
		});

		QUnit.test("규칙이 지워졌으면 그룹의 값만으로 찾고, 해시로 저장된 그룹은 링크가 아니다", async function (assert) {
			const hashed = "username sha256:" + "ab".repeat(32);
			const summary = rolled(2, 0);
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: [group(2, { distinct_count: 4 }), group(1, { group_key: hashed })] }));
			// 규칙을 읽기 전에도 그룹은 보이고 값만으로 찾는다.
			assert.equal(target($("#alert-groups-list a"))[1].q, "src_ip=10.0.0.2");
			assert.equal($("#alert-groups-list li").first().find(".number").text(), "서로 다른 값 4개 · 이벤트 2건");
			await take("GET /api/v1/rules/" + RULE).reply(404, NOT_FOUND);
			assert.equal(target($("#alert-groups-list a"))[1].q, "src_ip=10.0.0.2");
			assert.equal($("#alert-groups-list a").length, 1);
			assert.equal($("#alert-groups-list li").eq(1).find(".group-top").text(), hashed + "(값이 길어 줄여 저장됨. 검색으로 바로 찾을 수 없음)이벤트 1건");
			assert.true($("#alert-related").text().startsWith("규칙이 지워져 탐지할 때의 검색식을 알 수 없습니다."));
			assert.equal($("#alert-related a").length, 0);
		});

		QUnit.test("서로 다른 값을 세는 규칙이면 규칙을 읽은 뒤 그 필드의 이름을 붙인다", async function (assert) {
			const summary = rolled(1, 0, { title: "묶음: src_ip=10.0.0.1" });
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: [group(1, { distinct_count: 4 })] }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule({ distinct_field: "username" }));
			assert.equal($("#alert-groups-list .number").text(), "서로 다른 username 4개 · 이벤트 1건");
			assert.true($("#alert-groups-list").text().endsWith("억제 시간 동안 새로 걸린 그룹이 여기에 더해집니다."));
			assert.true($("#alert-groups-tools").prop("hidden"), "그룹이 10개 이하면 찾기와 순서가 없다");
		});

		QUnit.test("새 그룹은 맨 위에 모두 보이고, 그 끝의 금에서 확인하면 본 수를 보내고 표시가 사라진다", async function (assert) {
			await openRolled(17, 5);
			assert.equal(news(), 12, "새 그룹이 10개를 넘어도 모두 보인다");
			assert.equal(keys().length, 12);
			assert.equal($("#alert-groups-title").text(), "그룹 · src_ip 17개 · 새 그룹 12개");
			assert.equal($(".groups-new").text(), "새 그룹 12개 · 마지막으로 확인한 5개 뒤에 더해졌습니다. 아래 목록으로");
			assert.equal($("#alert-groups-list .groups > li").index($(".groups-mark")), 12, "금은 마지막 새 그룹의 바로 아래다");
			assert.true($(".groups-mark").text().startsWith("여기까지 새 그룹 12개 새 그룹 확인"));
			assert.equal($("#alerts-list .alert-new").first().text(), "＋ 새 그룹 12개");
			assert.true($("#alert-glance").text().includes("그룹 17개 (새 그룹 12)"));
			button("아래 목록으로").trigger("click");
			assert.equal(document.activeElement, $("#alert-groups-list li")[0]);

			// 쓰던 메모가 있어도 남는다.
			type("note", "쓰던 메모");
			$("#alert-confirm").trigger("click");
			const request = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(request.body, { status: "investigating", group_count: 17 }, "같은 상태를 본 수와 함께 다시 보낸다");
			assert.equal($("#alert-notice").text(), "새 그룹을 확인하는 중…");
			$("#alert-close").trigger("focus"); // 기다리는 동안 focus를 옮기지 않았으면 그룹 제목으로 간다.
			await request.reply(200, alert(1, rolled(17, 17)));
			await takeSummary();
			assert.equal(news(), 0);
			assert.equal($(".groups-mark, #alert-confirm, .groups-new").length, 0);
			assert.equal($("#alert-groups-title").text(), "그룹 · src_ip 17개");
			assert.equal($("#alert-notice").text(), "새 그룹을 확인했습니다. 상태는 그대로입니다.");
			assert.equal(document.activeElement.id, "alert-groups-title");
			assert.equal($("#alerts-list .alert-new").first().text(), "");
			assert.equal($("#alert-note").val(), "쓰던 메모");
			type("note", "");
		});

		// 응답을 기다리는 사이 사용자가 쓰고 있을 수 있는 곳. 어느 응답도 여기의 focus와 글을 건드리지 않는다.
		const TYPING = { "메모": "#alert-note", "담당자": "#alert-assignee", "값으로 찾기": "#alert-groups-find", "목록의 조건": "#alerts-group" };
		function typeIn(selector) { $(selector).trigger("focus").val("쓰던 글").trigger("input"); }
		function still(selector) { return [document.activeElement === $(selector)[0], $(selector).val(), drawer().open]; }
		function forget(selector) { $(selector).val("").trigger("input"); }
		// 상자가 있으면 늘 참이어야 하는 것: 다시 눌러 보내는 수 = 거절된 요청이 보낸 수 + 상자에 있는 그룹의 수.
		// "닫힘으로 변경"을 다시 눌러 그것을 확인하고 요청을 돌려준다.
		function closeAgain(assert) {
			const [, from, to] = $("#alert-state .alert-grown > p b").text().replaceAll(",", "").match(/\((\d+)개 → (\d+)개\)/).map(Number);
			const shown = $("#alert-state .alert-grown li").length;
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual([to, patch.body.group_count], [from + shown, from + shown], "보내는 수 = 보낸 수 " + from + " + 상자의 " + shown);
			return patch;
		}

		QUnit.test.each("확인하는 사이 그룹이 더해졌으면 상세를 다시 그리지 않고 그룹만 읽으며, 쓰던 곳의 focus와 글이 남는다", TYPING, async function (assert, selector) {
			await openRolled(12, 11);
			$("#alert-confirm").trigger("click");
			typeIn(selector);
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(13, 12)));
			await takeSummary();
			assert.deepEqual(still(selector), [true, "쓰던 글", true]);
			assert.false($("#alert-body").prop("inert"), "상세를 잠그지 않는다");
			assert.equal($("#alert-state [role=status]").text(), "새 그룹을 확인했습니다. 상태는 그대로입니다.", "불러오는 중으로 바꾸지 않는다");
			const read = take("GET /api/v1/alerts/a1");
			assert.equal(network.count(), 0, "규칙은 다시 읽지 않는다");
			assert.deepEqual([$("#alert-groups-title").text(), $("#alerts-list .number").first().text()], ["그룹 · src_ip 12개", "그룹 13개"], "읽을 때까지 상세의 수는 본 목록의 것이고, 줄은 서버의 수다");
			forget("#alert-groups-find"); // 찾는 값이 있으면 아래에서 줄 수를 셀 수 없다.
			$(selector).trigger("focus");
			await read.reply(200, detail({ ...rolled(13, 12), groups: [group(99)].concat(groups(12)) }));
			assert.deepEqual([keys().length, keys()[0], news(), $("#alert-groups-title").text()], [10, "src_ip=10.0.0.99", 1, "그룹 · src_ip 13개 · 새 그룹 1개"], "서버는 보낸 수까지만 확인한다. 남은 것이 새 그룹이다");
			assert.deepEqual([document.activeElement === $(selector)[0], drawer().open, $("#alert-notice").text()], [true, true, "새 그룹을 확인했습니다. 상태는 그대로입니다."]);
			for (const each of Object.values(TYPING)) forget(each);
		});

		QUnit.test("확인한 뒤 쓰고 있지 않으면 focus는 그룹 제목이고, 더해진 그룹을 읽지 못하면 목록을 두고 다시 읽는 버튼을 보인다", async function (assert) {
			await openRolled(3, 2);
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(4, 3)));
			await takeSummary();
			assert.equal(document.activeElement.id, "alert-groups-title");
			await take("GET /api/v1/alerts/a1").reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			assert.deepEqual([keys().length, document.activeElement.id], [3, "alert-groups-title"], "앞의 목록은 남는다");
			// 읽지 못한 채 닫으면 본 수만 보낸다. 서버가 거절하며 더해진 그룹을 준다.
			button("닫힘으로 변경").trigger("click");
			const early = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(early.body, { status: "closed", group_count: 3 }, "보지 못한 그룹을 본 것으로 보내지 않는다");
			await early.reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			const $unread = function () { return $("#alert-groups-new [role=status]"); };
			assert.equal($unread().text(), "그 사이 더해진 그룹을 읽지 못했습니다. 아래 목록과 수는 그 전의 것입니다. 그룹 다시 읽기");
			assert.equal($unread().children(".state-warning").length, 1, "보통 안내와 달리 경고 표시가 있다");
			assert.true(!!($unread()[0].compareDocumentPosition($("#alert-groups-list")[0]) & Node.DOCUMENT_POSITION_FOLLOWING) && $("#alert-groups-title").nextAll().first().has($unread()).length === 1, "그룹 제목 바로 아래, 목록보다 앞이다");
			button("그룹 다시 읽기").trigger("click");
			await take("GET /api/v1/alerts/a1").reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			assert.true($unread().text().startsWith("다시 읽지 못했습니다. 그 사이 더해진 그룹을 읽지 못했습니다."), "또 실패하면 화면이 바뀐다");
			assert.equal(document.activeElement.id, "alert-groups-title");
			button("그룹 다시 읽기").trigger("click");
			assert.true(drawer().contains(document.activeElement), "누른 버튼이 사라져도 focus가 상세 안에 있다");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(4, 3), groups: groups(4) }));
			assert.deepEqual([keys().length, news(), button("그룹 다시 읽기").length, $("#alert-groups-note").text().includes("그룹 4개")], [4, 1, 0, true]);
			button("닫힘으로 변경").trigger("click");
			const late = take("PATCH /api/v1/alerts/a1/status");
			assert.equal(late.body.group_count, 4, "읽은 뒤에는 그 수를 보낸다");
			await late.reply(200, alert(1, rolled(4, 4, { status: "closed" })));
			await takeSummary();
		});

		QUnit.test.each("닫기의 409와 상태 변경의 응답도 쓰던 곳의 focus와 글을 건드리지 않는다", TYPING, async function (assert, selector) {
			await openRolled(12, 0, { status: "open" });
			button("닫힘으로 변경").trigger("click");
			typeIn(selector);
			await take("PATCH /api/v1/alerts/a1/status").reply(409, grownBy(6, 12, { status: "open" }));
			await takeSummary();
			assert.deepEqual(still(selector), [true, "쓰던 글", true], "찾던 값도 그대로다. 더해진 그룹은 상자에 모두 있다");
			assert.equal($("#alert-state .alert-grown li").length, 6);
			button("조사 중으로 변경").trigger("click");
			typeIn(selector);
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(18, 18, { status: "investigating" })));
			await takeSummary();
			assert.deepEqual(still(selector), [true, "쓰던 글", true]);
			assert.equal($("#alert-state .alert-grown").length, 0, "상태를 바꾸는 데 성공하면 상자는 사라진다");
			for (const each of Object.values(TYPING)) forget(each);
		});

		const FAIL = { code: "internal", message: "m", details: {}, request_id: "r" };
		QUnit.test("그룹만 다시 읽어도 제목, 합, 최근 탐지, 관련 검색의 끝이 새것이고, 겹친 읽기는 마지막 것만 쓴다", async function (assert) {
			await openRolled(12, 11);
			const sum = $("#alert-sum").text();
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(13, 12)));
			await takeSummary();
			await take("GET /api/v1/alerts/a1").reply(500, FAIL);
			button("그룹 다시 읽기").trigger("click");
			const failing = take("GET /api/v1/alerts/a1");
			button("그룹 다시 읽기").trigger("click");
			const first = take("GET /api/v1/alerts/a1");
			button("그룹 다시 읽기").trigger("click");
			const second = take("GET /api/v1/alerts/a1");
			await failing.reply(500, FAIL);
			assert.false($("#alert-groups-new [role=status]").text().startsWith("다시 읽지 못했습니다."), "버린 읽기의 실패도 세지 않는다");
			await first.reply(200, detail({ ...rolled(13, 12, { title: "먼저 보낸 읽기" }), groups: [group(98)].concat(groups(12)) }));
			assert.deepEqual([$("#alert-title").text(), $("#alert-groups-title").text()], ["묶음: src_ip 12개", "그룹 · src_ip 12개"], "앞의 읽기의 답은 버린다");
			const now = rolled(14, 12, { title: "묶음: src_ip 14개", event_count: 98765, last_seen: "2026-12-24T03:00:00Z", status: "closed", assignee: "남" });
			await second.reply(200, detail({ ...now, groups: [group(99), group(98)].concat(groups(12)) }));
			assert.deepEqual([$("#alert-title").text(), $("#alert-groups-title").text(), $("#alert-last").text()], ["묶음: src_ip 14개", "그룹 · src_ip 14개 · 새 그룹 2개", MiniSIEM.format.time("2026-12-24T03:00:00Z")]);
			assert.notEqual($("#alert-sum").text(), sum, "이벤트의 합");
			assert.equal(target($("#alert-related a")[0])[1].to, "2026-12-24T03:00:00.001Z", "옛 기간으로 찾으면 더해진 그룹의 이벤트가 빠진다");
			assert.equal($("#alert-state b.alert-status").text(), "조사 중", "상태는 받지 않는다");
		});

		QUnit.test("그룹을 읽는 사이 다른 Alert로 가면 거기에는 읽지 못했다는 글이 없고, 변경이 성공해 다시 읽는 동안에도 그 글은 보이지 않는다", async function (assert) {
			const two = [alert(1, rolled(12, 11)), alert(2, rolled(5, 5))];
			await (await start("#/alerts?id=a1")).reply(200, { items: two, next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(12, 11), groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(13, 12)));
			await takeSummary();
			const dropped = take("GET /api/v1/alerts/a1");
			await visit("#/alerts?id=a2");
			assert.true(dropped.aborted);
			await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", ...rolled(5, 5), groups: groups(5) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			button("닫힘으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a2/status").reply(500, FAIL);
			assert.equal($("#alert-groups-new [role=status]").length, 0, "앞의 Alert의 읽기다");
			// 읽지 못한 채 두었다가 변경이 성공하면 다시 읽는다. 읽는 동안 "읽지 못했습니다"가 잠깐 보이지 않는다.
			button("닫힘으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a2/status").reply(200, alert(2, rolled(6, 5, { status: "closed" })));
			await takeSummary();
			await take("GET /api/v1/alerts/a2").reply(500, FAIL);
			assert.equal($("#alert-groups-new [role=status]").length, 1);
			const row = function () { return $("#alerts-list li[data-id=a2] .number").text(); };
			assert.equal(row(), "그룹 6개");
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a2/status").reply(500, FAIL);
			assert.deepEqual([row(), $("#alert-groups-title").text()], ["그룹 6개", "그룹 · src_ip 5개"], "실패한 변경이 줄을 본 목록의 수로 되돌리지 않는다");
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a2/status").reply(200, alert(2, rolled(7, 5)));
			await takeSummary();
			assert.equal($("#alert-groups-new [role=status]").length, 0, "읽는 중이다");
			await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", ...rolled(7, 5), groups: groups(7) }));
			assert.deepEqual([$("#alert-groups-title").text(), $("#alert-groups-new [role=status]").length], ["그룹 · src_ip 7개 · 새 그룹 2개", 0]);
		});

		QUnit.test("그룹을 읽는 사이 상태를 바꾸면 그 읽기의 답은 버리고, 바꾸지 못하면 읽지 못했다고 알린다", async function (assert) {
			await openRolled(12, 11);
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(13, 12)));
			await takeSummary();
			const read = take("GET /api/v1/alerts/a1");
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			assert.equal(patch.body.group_count, 12);
			await read.reply(200, detail({ ...rolled(13, 12), groups: [group(99)].concat(groups(12)) }));
			assert.equal($("#alert-groups-title").text(), "그룹 · src_ip 12개", "바꾸는 중에 온 답으로 수를 올리지 않는다. 올리면 보낸 수와 어긋난다");
			await patch.reply(500, FAIL);
			assert.true($("#alert-groups-new [role=status]").text().startsWith("그 사이 더해진 그룹을 읽지 못했습니다."), "수가 어긋난 채 다시 읽을 길이 없으면 안 된다");
			button("그룹 다시 읽기").trigger("click");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(13, 12), groups: [group(99)].concat(groups(12)) }));
			assert.deepEqual([$("#alert-groups-title").text(), $("#alert-groups-new [role=status]").length], ["그룹 · src_ip 13개 · 새 그룹 1개", 0]);
		});

		QUnit.test.each("닫지 못한 뒤 다시 읽은 상태가 닫힘이면 다시 누르라는 상자를 남기지 않는다", ["조건이 바뀌어 다시 읽음", "다시 눌렀더니 다른 곳에서 먼저 닫음"], async function (assert, path) {
			const closed = detail({ ...rolled(18, 18, { status: "closed" }), groups: grownBy(6, 12).details.groups.concat(groups(12)) });
			await openRolled(12, 0, { status: "open" });
			button("닫힘으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(409, grownBy(6, 12, { status: "open" }));
			await takeSummary();
			assert.equal($("#alert-state .alert-grown").length, 1);
			if (path.startsWith("조건")) {
				await visit("#/alerts?id=a1&severity=4");
				await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(18, 18, { status: "closed" }))], next_cursor: null });
			} else {
				button("닫힘으로 변경").trigger("click");
				await take("PATCH /api/v1/alerts/a1/status").reply(409, { code: "conflict", message: "m", details: {}, request_id: "r" });
				await takeSummary();
			}
			await take("GET /api/v1/alerts/a1").reply(200, closed);
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([$("#alert-state .alert-grown").length, $("#alert-state b.alert-status").text(), news()], [0, "닫힘", 0]);
		});

		QUnit.test("좁힌 채 닫지 못한 뒤 그룹이 또 늘면(+6, 다시 읽어 +7) 상자에 처음 본 수 뒤의 13개가 모두 있고, 다시 누르면 그 수를 보낸다", async function (assert) {
			await openRolled(12, 0, { status: "open" }, undefined, "#/alerts?group=src_ip%3D10.0.0.3&id=a1");
			assert.equal(keys().length, 1, "좁혀져 있다");
			button("닫힘으로 변경").trigger("click");
			const six = grownBy(6, 12, { status: "open" });
			await take("PATCH /api/v1/alerts/a1/status").reply(409, six);
			await takeSummary();
			assert.deepEqual([$("#alert-state .alert-grown li").length, keys().length], [6, 1]);
			// 다시 좁혀(조건을 바꿔) 상세를 다시 읽는다. 그사이 일곱이 더 더해졌다.
			await visit("#/alerts?group=src_ip%3D10.0.0.3&id=a1&severity=4");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(18, 0, { status: "open" }))], next_cursor: null, group: "src_ip=10.0.0.3" });
			const seven = Array.from({ length: 7 }, function (_, i) { return group(207 - i); });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(25, 0, { status: "open" }), groups: seven.concat(six.details.groups, groups(12)) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown > p b").text(), "닫지 않았습니다. 누르는 사이 그룹 13개가 더해졌습니다 (12개 → 25개)");
			assert.deepEqual(texts($("#alert-state .alert-grown li .group-top > .mono")), seven.concat(six.details.groups).map(function (g) { return g.group_key; }), "아래 목록이 좁혀져 있어도 상자에 모두 있다");
			assert.equal(keys().length, 1);
			assert.equal($("#alerts-list .number").first().text(), "그룹 25개", "목록의 줄도 상세가 읽은 수가 된다");
			const patch = closeAgain(assert);
			assert.equal(patch.body.group_count, 25);
			// 그룹만 다시 읽어도 상자는 지금 값이다.
			await patch.reply(500, FAIL);
			$("#alert-confirm").length; // 열린 Alert라 확인 버튼은 없다.
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(25, 25)));
			await takeSummary();
			assert.equal($("#alert-state .alert-grown").length, 0, "상태를 바꾸면 상자는 사라진다");
		});

		QUnit.test("닫지 못한 뒤 그룹만 다시 읽어도 상자가 지금 값이고 스크롤 자리가 남으며, 읽지 못한 채 실패해도 목록의 줄은 서버의 수다", async function (assert) {
			const $style = $("<style>").text(".grown-all { max-height: 40px; overflow-y: auto; }").appendTo("head");
			await openRolled(12, 11);
			// 확인하는 사이 하나가 더해졌고 그것을 읽지 못했다. 줄은 서버의 수(13, 새 그룹 1)다.
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(13, 12)));
			await takeSummary();
			await take("GET /api/v1/alerts/a1").reply(500, FAIL);
			const row = function () { return [$("#alerts-list li").first().children(".number").text(), $("#alerts-list li").first().find(".alert-new").text()]; };
			const server = row();
			assert.equal(server[0], "그룹 13개");
			// 닫기를 기다리며 "그룹 다시 읽기"가 먼저 끝나고 닫기가 실패한다. 상태 자리는 읽은 뒤의 Alert로 그린다.
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			button("그룹 다시 읽기").trigger("click");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(13, 12), groups: [group(99)].concat(groups(12)) }));
			await patch.reply(500, FAIL);
			assert.deepEqual([row(), $("#alert-groups-note").text().includes("그룹 13개")], [server, true], "실패한 변경이 줄의 새 그룹을 지우지 않는다");
			// 닫지 못한다(13 → 21). 그사이 조사 중으로 바꾸려다 그룹이 또 늘어 그룹만 읽는다.
			button("닫힘으로 변경").trigger("click");
			const body = grownBy(8, 13);
			await take("PATCH /api/v1/alerts/a1/status").reply(409, body);
			await takeSummary();
			const all = body.details.groups.concat([group(99)], groups(12));
			await visit("#/alerts?id=a1&severity=4");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(21, 12))], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(21, 12), groups: all }));
			const late = take("GET /api/v1/rules/" + RULE);
			$("#alert-state .grown-all").scrollTop(30).trigger("focus");
			assert.equal($("#alert-state .grown-all").scrollTop(), 30, "시험의 준비");
			await late.reply(200, rule());
			assert.deepEqual([$("#alert-state .grown-all").scrollTop(), $(document.activeElement).is(".grown-all"), $("#alert-state .alert-grown li").length], [30, true, 9], "규칙이 와 상자를 다시 그려도 보던 자리와 focus가 남는다. 상자는 처음 실패한 닫기가 보낸 12 뒤의 아홉이다");
			$style.remove();
			await closeAgain(assert).reply(200, alert(1, rolled(21, 21, { status: "closed" })));
			await takeSummary();
		});

		QUnit.test.each("닫기의 답을 잃은 뒤 다시 읽으면, 그사이 더해진 그룹이 상자와 새로로 보이고 늘지 않았으면 지금과 같다", {
			"500, 늘었음": [500, 5], "500, 늘지 않음": [500, 0], "끊김, 늘었음": [0, 5], "끊김, 늘지 않음": [0, 0], "401, 늘었음": [401, 5], "401, 늘지 않음": [401, 0],
		}, async function (assert, [code, more]) {
			await openRolled(17, 0, { status: "open" });
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			assert.equal($("#alert-state .alert-grown").length, 0, "답을 기다리는 동안에는 상자가 없다");
			const now = rolled(17 + more, 0, { status: "open" });
			const reread = detail({ ...now, groups: Array.from({ length: more }, function (_, i) { return group(300 - i); }).concat(groups(17)) });
			if (code === 401) {
				await patch.reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
				const closed = new Promise(function (resolve) { $("#login-dialog").one("close", function () { setTimeout(resolve); }); });
				$("#login-password").val("right");
				$("#login-form").trigger("submit");
				await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
				await closed;
				while (network.count()) {
					const request = network.take(), name = request.name.split("?")[0];
					if (name === "GET /api/v1/alerts") await request.reply(200, { items: [alert(1, now)], next_cursor: null });
					else if (name === "GET /api/v1/alerts/a1") await request.reply(200, reread);
					else if (name === "GET /api/v1/rules/" + RULE) await request.reply(200, rule());
					else await request.reply(503, {});
				}
			} else {
				await patch.reply(code, code ? FAIL : "");
				assert.equal($("#alert-state .alert-grown").length, 0, "늘었는지 아직 모른다");
				button("Alert 다시 읽기").trigger("click");
				await take("GET /api/v1/alerts/a1").reply(200, reread);
				await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			}
			assert.deepEqual([$("#alert-state .alert-grown li").length, news(), $("#alert-groups-title").text()],
				[more, more, "그룹 · src_ip " + (17 + more) + "개" + (more ? " · 새 그룹 " + more + "개" : "")]);
			let again;
			if (more) again = closeAgain(assert);
			else {
				button("닫힘으로 변경").trigger("click");
				again = take("PATCH /api/v1/alerts/a1/status");
			}
			assert.equal(again.body.group_count, 17 + more);
			await again.reply(200, alert(1, rolled(17 + more, 17 + more, { status: "closed" })));
			await takeSummary();
			assert.equal($("#alert-state .alert-grown").length, 0);
		});

		QUnit.test("닫기의 답을 기다리는 사이 다시 읽어 그룹이 늘어 있어도 상자는 답이 온 뒤에 나오고, 이미 보이던 상자는 다시 누른 동안에도 남는다", async function (assert) {
			await openRolled(17, 0, { status: "open" });
			const reread = async function (hash, n) {
				await visit(hash);
				await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(n, 0, { status: "open" }))], next_cursor: null });
				await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(n, 0, { status: "open" }), groups: Array.from({ length: n - 17 }, function (_, i) { return group(300 - i); }).concat(groups(17)) }));
				await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			};
			button("닫힘으로 변경").trigger("click");
			const first = take("PATCH /api/v1/alerts/a1/status");
			await reread("#/alerts?id=a1&severity=4", 19);
			assert.equal($("#alert-state .alert-grown").length, 0, "아직 닫지 못한 것이 아니다");
			await first.reply(500, FAIL);
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(19, 0, { status: "open" }), groups: [group(300), group(299)].concat(groups(17)) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown li").length, 2);
			const second = closeAgain(assert);
			await reread("#/alerts?id=a1", 20);
			assert.equal($("#alert-state .alert-grown li").length, 3, "닫지 못한 것은 이미 사실이다");
			await second.reply(200, alert(1, rolled(20, 19, { status: "closed" })));
			await takeSummary();
			while (network.count()) await network.take().reply(503, {});
		});

		QUnit.test("닫기의 답을 기다리는 사이 다른 Alert를 보고 돌아와도, 닫지 못하면 더해진 그룹이 상자에 모두 있다", async function (assert) {
			const two = [alert(1, rolled(3, 0, { status: "open" })), alert(2, rolled(5, 5))];
			await (await start("#/alerts?id=a1")).reply(200, { items: two, next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(3, 0, { status: "open" }), groups: groups(3) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			await visit("#/alerts?id=a2");
			await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2", ...rolled(5, 5), groups: groups(5) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			await visit("#/alerts?id=a1");
			const now = detail({ ...rolled(9, 0, { status: "open" }), groups: Array.from({ length: 6 }, function (_, i) { return group(300 - i); }).concat(groups(3)) });
			await take("GET /api/v1/alerts/a1").reply(200, now);
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown").length, 0);
			const body = grownBy(6, 3, { status: "open" });
			await patch.reply(409, body);
			await takeSummary();
			await take("GET /api/v1/alerts/a1").reply(200, now);
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown li").length, 6);
			await closeAgain(assert).reply(200, alert(1, rolled(9, 9, { status: "closed" })));
			await takeSummary();
		});

		QUnit.test("조사 중으로 바꾸다 답을 잃은 것은 닫지 못한 것이 아니고, 읽지 못한 표시가 있는 채 닫지 못하면 표시가 사라지고 상자가 맞으며, 늦게 온 옛 그룹 읽기는 버린다", async function (assert) {
			await openRolled(12, 11, { status: "open" });
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(500, FAIL);
			button("Alert 다시 읽기").trigger("click");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(13, 11, { status: "open" }), groups: [group(99)].concat(groups(12)) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown").length, 0, "닫으려던 것이 아니다");
			// 조사 중으로 바꾸는 사이 하나가 더해졌다. 그룹을 읽으니 그사이 하나가 더 있어 줄의 수(14)보다 크다.
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(14, 13)));
			await takeSummary();
			assert.equal($("#alerts-list .number").first().text(), "그룹 14개");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(15, 13), groups: [group(101), group(100), group(99)].concat(groups(12)) }));
			assert.deepEqual([$("#alerts-list .number").first().text(), $("#alert-groups-title").text()], ["그룹 15개", "그룹 · src_ip 15개 · 새 그룹 2개"], "줄도 읽은 수가 된다");
			// 또 바꾸는 사이 늘었는데 이번에는 읽지 못했다. 표시가 있는 채 닫는다. 다시 읽기도 눌러 두었고 그 답은 거절보다 늦게 온다.
			$("#alert-confirm").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(16, 15)));
			await takeSummary();
			await take("GET /api/v1/alerts/a1").reply(500, FAIL);
			assert.equal($("#alert-groups-new [role=status]").length, 1);
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			assert.equal(patch.body.group_count, 15);
			button("그룹 다시 읽기").trigger("click");
			const old = take("GET /api/v1/alerts/a1");
			const body = grownBy(3, 15);
			await patch.reply(409, body);
			await takeSummary();
			assert.deepEqual([$("#alert-groups-new [role=status]").length, $("#alert-state .alert-grown li").length], [0, 3], "보낸 수 뒤의 그룹을 모두 받았다");
			await old.reply(200, detail({ ...rolled(16, 15), groups: [group(102), group(101), group(100), group(99)].concat(groups(12)) }));
			assert.deepEqual([$("#alert-state .alert-grown li").length, $("#alert-groups-title").text().startsWith("그룹 · src_ip 18개")], [3, true], "옛 읽기가 수를 되돌리지 않는다");
			await closeAgain(assert).reply(200, alert(1, rolled(18, 18, { status: "closed" })));
			await takeSummary();
		});

		QUnit.test("두 번 닫지 못하면 처음 누른 뒤에 더해진 그룹이 모두 상자에 있고, 규칙이 거절보다 늦게 와도 관련 검색은 늘어난 기간이다", async function (assert) {
			const open = rolled(12, 0, { status: "open" });
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, open)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...open, groups: groups(12) }));
			const late = take("GET /api/v1/rules/" + RULE);
			button("닫힘으로 변경").trigger("click");
			const first = grownBy(6, 12, { status: "open", last_seen: "2026-12-24T03:00:00Z" });
			await take("PATCH /api/v1/alerts/a1/status").reply(409, first);
			await takeSummary();
			await late.reply(200, rule());
			assert.true(decodeURIComponent($("#alert-related a").attr("href")).includes("to=2026-12-24T03:00:00"), "더해진 그룹의 이벤트가 빠지지 않는다");
			assert.equal($("#alert-state .alert-grown li a").first().attr("href"), $("#alert-groups-list li a").first().attr("href"), "상자의 링크도 규칙의 검색식으로 다시 그린다");
			const second = grownBy(1, 18, { status: "open" });
			second.details.groups = [group(120)];
			await closeAgain(assert).reply(409, second);
			await takeSummary();
			assert.deepEqual([$("#alert-state .alert-grown li").length, news(), $("#alert-state .alert-grown > p b").text().includes("(12개 → 19개)")], [7, 7, true], "상자는 처음 누른 뒤에 더해진 것 모두다");
			await visit("#/alerts?id=a1&severity=4");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(19, 0, { status: "open" }))], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(19, 0, { status: "open" }), groups: [group(120)].concat(first.details.groups, groups(12)) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([$("#alert-state .alert-grown li").length, news()], [7, 7], "다시 읽은 뒤에도");
			await closeAgain(assert).reply(200, alert(1, rolled(19, 19, { status: "closed" })));
			await takeSummary();
		});

		QUnit.test("닫지 못한 뒤 상세를 몇 번 다시 읽어도, 다시 로그인해도 상자와 새로 표시가 남고, 다른 Alert로 가거나 닫으면 사라진다", async function (assert) {
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, rolled(12, 0, { status: "open" })), alert(2)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(12, 0, { status: "open" }), groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			button("닫힘으로 변경").trigger("click");
			const body = grownBy(6, 12, { status: "open" }), all = body.details.groups.concat(groups(12));
			await take("PATCH /api/v1/alerts/a1/status").reply(409, body);
			await takeSummary();
			const shows = function () { return [$("#alert-state .alert-grown li").length, $("#alert-state .alert-grown").next()[0] === $("#alert-state .actions")[0], news()]; };
			assert.deepEqual(shows(), [6, true, 6]);
			const reread = async function (hash) {
				await visit(hash);
				await take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(18, 0, { status: "open" })), alert(2)], next_cursor: null });
				return take("GET /api/v1/alerts/a1");
			};
			// 한 번, 그리고 그 답이 오기 전에 한 번 더.
			const first = await reread("#/alerts?id=a1&severity=4");
			assert.equal($("#alert-state .alert-grown").length, 0, "읽는 동안에는 상태 자리가 불러오는 중이다");
			const second = await reread("#/alerts?id=a1&severity=3");
			assert.true(first.aborted);
			await second.reply(200, detail({ ...rolled(18, 0, { status: "open" }), groups: all }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual(shows(), [6, true, 6], "다시 읽은 뒤에도");
			// 로그인이 만료된 채 다시 읽고, 다시 로그인한다.
			const third = await reread("#/alerts?id=a1&severity=2");
			await third.reply(401, { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" });
			const closed = new Promise(function (resolve) { $("#login-dialog").one("close", function () { setTimeout(resolve); }); });
			$("#login-password").val("right");
			$("#login-form").trigger("submit");
			await take("POST /api/v1/login").reply(200, { username: $("#login-username").val() });
			await closed;
			while (network.count()) { // 다시 로그인하면 보던 주소를 그대로 다시 읽는다.
				const request = network.take(), name = request.name.split("?")[0];
				if (name === "GET /api/v1/alerts") await request.reply(200, { items: [alert(1, rolled(18, 0, { status: "open" })), alert(2)], next_cursor: null });
				else if (name === "GET /api/v1/alerts/a1") await request.reply(200, detail({ ...rolled(18, 0, { status: "open" }), groups: all }));
				else if (name === "GET /api/v1/rules/" + RULE) await request.reply(200, rule());
				else await request.reply(503, {});
			}
			assert.deepEqual(shows(), [6, true, 6], "다시 로그인한 뒤에도");
			const patch = closeAgain(assert);
			assert.equal(patch.body.group_count, 18, "상자가 있는 채로만 더해진 수를 보낸다");
			await patch.reply(200, alert(1, rolled(18, 18, { status: "closed" })));
			await takeSummary();
			assert.deepEqual([$("#alert-state .alert-grown").length, news()], [0, 0]);

			// 다른 Alert로 갔다 오면 없다.
			button("조사 중으로 변경").trigger("click");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(18, 18)));
			await takeSummary();
			button("닫힘으로 변경").trigger("click");
			const later = grownBy(1, 18);
			later.details.groups = [group(120)]; // 앞에서 받은 것과 다른 그룹
			await take("PATCH /api/v1/alerts/a1/status").reply(409, later);
			await takeSummary();
			assert.equal($("#alert-state .alert-grown").length, 1);
			await visit("#/alerts?severity=2&id=a2");
			await take("GET /api/v1/alerts/a2").reply(200, detail({ id: "a2" }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			await visit("#/alerts?severity=2&id=a1");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(19, 18), groups: [group(101)].concat(all) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([$("#alert-state .alert-grown").length, news()], [0, 1], "서버가 아는 새 그룹만 남는다");
		});

		QUnit.test("이벤트 많은 순이거나 값으로 찾는 중에는 확인 버튼이 없고, 되돌리는 버튼이 focus를 확인에 둔다", async function (assert) {
			await openRolled(17, 15);
			$("#alert-groups-order").val("events").trigger("change");
			assert.deepEqual(keys().slice(0, 2), ["src_ip=10.0.0.17", "src_ip=10.0.0.16"]);
			assert.equal($("#alert-confirm, .groups-mark").length, 0, "새 그룹이 흩어져 다 봤는지 알 수 없다");
			assert.equal(news(), 2, "줄의 표시는 어느 순서에서나 남는다");
			$("#alert-groups-order").val("added").trigger("change");
			$("#alert-groups-find").val("0.0.1").trigger("input");
			assert.equal($("#alert-groups-count").text(), "17개 중 9개", "일부만 적어도 찾는다. 서버에 다시 묻지 않는다");
			assert.equal($("#alert-confirm").length, 0);
			button("최근에 더해진 순으로 보기").trigger("click");
			assert.deepEqual([$("#alert-groups-find").val(), $("#alert-groups-order").val(), $("#alert-groups-count").text()], ["", "added", ""]);
			assert.equal(document.activeElement.id, "alert-confirm");
			assert.equal(network.count(), 0);
		});

		QUnit.test("그룹으로 찾은 목록에서 열면 그 그룹으로 좁혀져 열리고, 찾는 값을 지우면 모두 보인다", async function (assert) {
			await openRolled(12, 0, {}, undefined, "#/alerts?group=src_ip%3D10.0.0.3&id=a1");
			assert.deepEqual(keys(), ["src_ip=10.0.0.3"], "서버가 돌려준 값과 똑같은 그룹만. src_ip=10.0.0.3이 든 다른 값은 없지만 일부가 같은 것을 함께 보이지 않는다");
			assert.equal($("#alert-groups-find").val(), "src_ip=10.0.0.3");
			assert.false($("#alert-groups-tools").prop("hidden"));
			$("#alert-groups-find").val("").trigger("input");
			assert.equal(keys().length, 10);
			// 조건에서 그룹을 빼면 앞의 값으로 좁히지 않는다. 상세가 목록보다 먼저 와도 같다.
			await visit("#/alerts?id=a2");
			const list = take("GET /api/v1/alerts");
			await take("GET /api/v1/alerts/a2").reply(200, alert(2, { ...rolled(12, 0), notes: [], evidence: { events: [], missing_event_ids: [], error: null }, groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal(keys().length, 10);
			await list.reply(200, { items: [alert(2, rolled(12, 0))], next_cursor: null });
			assert.deepEqual([keys().length, $("#alert-groups-find").val()], [10, ""]);
		});

		QUnit.test("닫는 사이에 그룹이 늘었으면 닫지 않고 더해진 그룹을 보이며, 다시 누르면 응답의 수를 보낸다", async function (assert) {
			await openRolled(3, 0, { status: "open" });
			type("note", "쓰던 메모");
			button("닫힘으로 변경").trigger("click");
			const first = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(first.body, { status: "closed", group_count: 3 });
			const added = [group(9, { group_key: HTML }), group(8), group(7), group(6), group(5), group(4)];
			const now = alert(1, rolled(9, 0, { status: "open", title: "묶음: src_ip 9개", event_count: 190 }));
			await first.reply(409, { code: "groups_changed", message: "m", request_id: "r", details: { alert: now, groups: added } });
			await takeSummary();
			const $box = $("#alert-state .alert-grown");
			assert.equal($box.attr("role"), "alert");
			assert.equal($box.children("p").first().text(), "닫지 않았습니다. 누르는 사이 그룹 6개가 더해졌습니다 (3개 → 9개)");
			assert.equal($box.find("li").length, 6, "더해진 그룹을 모두 담는다. 아래 목록에 맡기지 않는다");
			assert.deepEqual([$box.children("ul").hasClass("grown-all"), $box.children("ul").attr("tabindex"), $box.children("ul").attr("aria-label")], [true, "0", "더해진 그룹"], "다섯을 넘으면 목록만 스크롤한다");
			assert.false($box.text().includes("외 "));
			assert.equal($box.find("img").length, 0, "값은 글자다");
			assert.equal($box.next()[0], $("#alert-state .actions")[0], "상태 버튼 위");
			assert.equal(document.activeElement, $box[0], "버튼을 누를 때 focus는 이미 입력란을 떠났다. 상자로 옮긴다");
			assert.equal($("#alert-note").val(), "쓰던 메모");
			assert.equal(network.count(), 0, "상세를 다시 읽지 않는다. 응답의 값으로 고친다");
			// 상태는 그대로이고 제목, 수, 합, 그룹 목록, 줄이 응답의 값이 된다.
			assert.equal($("#alert-glance b").text(), "열림");
			assert.deepEqual([$("#alert-title").text(), $("#alert-groups-title").text(), $("#alert-sum").text().split(" ")[0]], ["묶음: src_ip 9개", "그룹 · src_ip 9개 · 새 그룹 6개", "190건"]);
			assert.deepEqual([keys().length, news()], [9, 6], "확인한 적이 없는 Alert에서도 방금 받은 그룹은 새로 보인다");
			assert.equal($(".groups-mark").text(), "여기까지 새 그룹 6개 ", "금에는 확인 버튼이 없다");
			assert.deepEqual([$("#alerts-list li").first().children("a").text(), $("#alerts-list li").first().children(".number").text()], ["묶음: src_ip 9개", "그룹 9개"]);

			// 또 늘면 같은 상자에 처음 누른 뒤에 더해진 것이 모두 나온다. 마지막 것만 보이면 앞의 것을 본 것으로 여기게 된다.
			const second = closeAgain(assert);
			assert.deepEqual(second.body, { status: "closed", group_count: 9 });
			await second.reply(409, { code: "groups_changed", message: "m", request_id: "r",
				details: { alert: alert(1, rolled(10, 0, { status: "open", title: "묶음: src_ip 10개" })), groups: [group(10)] } });
			await takeSummary();
			assert.equal($("#alert-state .alert-grown").length, 1);
			assert.equal($("#alert-state .alert-grown p").first().text(), "닫지 않았습니다. 누르는 사이 그룹 7개가 더해졌습니다 (3개 → 10개)");
			assert.deepEqual([keys().length, news(), $("#alert-state .alert-grown li").length], [10, 7, 7]);

			const third = closeAgain(assert);
			assert.deepEqual(third.body, { status: "closed", group_count: 10 });
			await third.reply(200, alert(1, rolled(10, 10, { status: "closed", title: "묶음: src_ip 10개" })));
			await takeSummary();
			assert.equal($("#alert-glance b").text(), "닫힘");
			assert.equal($("#alert-state .alert-grown").length, 0);
			assert.equal(news(), 0);
			assert.equal($("#alert-note").val(), "쓰던 메모");
			type("note", "");
		});

		const grownBy = function (n, from, fields) { // 닫는 사이 n개가 더해졌다는 409의 본문
			const added = Array.from({ length: n }, function (_, i) { return group(100 + n - i); });
			return { code: "groups_changed", message: "m", request_id: "r", details: { alert: alert(1, rolled(from + n, 0, { title: "묶음: src_ip " + (from + n) + "개", ...fields })), groups: added } };
		};

		QUnit.test("찾는 중이거나 다른 순서에서 닫지 못해도 찾는 값, 순서, focus는 그대로이고 더해진 그룹은 상자에 모두 있으며, 다시 누르면 응답의 수를 보낸다", async function (assert) {
			await openRolled(17, 15, { first_seen: "2026-12-24T01:00:00Z", last_seen: "2026-12-24T01:04:00Z" });
			$("#alert-groups-find").val("0.0.1").trigger("input");
			button("닫힘으로 변경").trigger("click");
			// 답을 기다리며 순서를 고르고 찾기에 이어 친다.
			$("#alert-groups-order").val("events").trigger("change");
			$("#alert-groups-find").trigger("focus").val("0.0.1 ab").trigger("input");
			const body = grownBy(6, 17, { confirmed_group_count: 15, first_seen: "2026-12-24T00:50:00Z", last_seen: "2026-12-24T01:09:00Z" });
			await take("PATCH /api/v1/alerts/a1/status").reply(409, body);
			await takeSummary();
			const want = body.details.groups.map(function (g) { return g.group_key; });
			assert.deepEqual(texts($("#alert-state .alert-grown li .group-top > .mono")), want, "상자에 모두 있다");
			assert.equal(target($("#alert-related a")[0])[1].to, "2026-12-24T01:09:00.001Z", "관련 이벤트 검색의 기간도 늘어난다");
			assert.deepEqual([$("#alert-groups-find").val(), $("#alert-groups-order").val(), document.activeElement.id, keys().length], ["0.0.1 ab", "events", "alert-groups-find", 0], "친 글, 고른 순서, focus를 되돌리지 않는다");
			$("#alert-groups-find").val("").trigger("input");
			$("#alert-groups-order").val("added").trigger("change");
			assert.deepEqual(keys().slice(0, 6), want, "아래 목록에서도 맨 위다");
			assert.equal(news(), 8, "앞의 새 그룹 둘과 방금 더해진 여섯");
			// 순서를 고르는 중이어도 focus를 가져가지 않는다.
			const held = closeAgain(assert);
			$("#alert-groups-order").trigger("focus");
			assert.equal(held.body.group_count, 23);
			await held.reply(409, (function () { const next = grownBy(1, 23, { confirmed_group_count: 15, first_seen: "2026-12-24T00:50:00Z", last_seen: "2026-12-24T01:09:00Z" }); next.details.groups = [group(129)]; return next; })());
			await takeSummary();
			assert.equal(document.activeElement.id, "alert-groups-order");
			$("#alert-close").trigger("focus"); // 치는 중이 아니면
			const again = closeAgain(assert);
			assert.equal(again.body.group_count, 24);
			await again.reply(409, (function () { const next = grownBy(1, 24, { confirmed_group_count: 15, first_seen: "2026-12-24T00:50:00Z", last_seen: "2026-12-24T01:09:00Z" }); next.details.groups = [group(130)]; return next; })());
			await takeSummary();
			assert.true($(document.activeElement).is(".alert-grown"), "focus는 상자로 간다");
			assert.deepEqual([$("#alert-first").text(), $("#alert-last").text()], ["2026-12-24T00:50:00Z", "2026-12-24T01:09:00Z"].map(MiniSIEM.format.time), "탐지 시각도 응답의 값이 된다");
		});

		QUnit.test("닫지 못한 것을 상세를 다시 읽는 사이에 알면, 다시 읽은 뒤에도 상자가 있고 더해진 그룹이 새로 보인다", async function (assert) {
			await openRolled(12, 0, {}, undefined, "#/alerts?group=src_ip%3D10.0.0.3&id=a1");
			assert.equal(keys().length, 1, "목록에서 찾은 그룹으로 좁혀져 있다");
			button("닫힘으로 변경").trigger("click");
			const patch = take("PATCH /api/v1/alerts/a1/status");
			await visit("#/alerts?group=src_ip%3D10.0.0.3&id=a1&severity=4"); // 조건이 바뀌어 상세를 다시 읽는다.
			const list = take("GET /api/v1/alerts");
			take("GET /api/v1/alerts/a1");
			const body = grownBy(6, 12);
			await patch.reply(409, body);
			await takeSummary();
			const later = group(200); // 다시 읽는 사이 하나가 더 더해졌다.
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(19, 0), groups: [later].concat(body.details.groups, groups(12)) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-state .alert-grown").length, 1, "상자가 남는다");
			assert.equal($("#alert-state .alert-grown").next()[0], $("#alert-state .actions")[0], "다시 누를 상태 버튼의 위");
			assert.deepEqual([$("#alert-state .alert-grown li").length, $("#alert-groups-find").val(), keys()], [7, "src_ip=10.0.0.3", ["src_ip=10.0.0.3"]], "다시 읽는 사이 더해진 것까지 상자에 있고, 찾던 값은 그대로다");
			assert.deepEqual(texts($("#alert-state .alert-grown li .group-top > .mono")), [later].concat(body.details.groups).map(function (g) { return g.group_key; }));
			$("#alert-groups-find").val("").trigger("input");
			assert.deepEqual(keys().slice(0, 7), [later].concat(body.details.groups).map(function (g) { return g.group_key; }));
			assert.equal(news(), 7, "확인한 적이 없는 Alert에서도 새로 보인다");
			// 목록이 늦게 와도 사용자가 지운 값으로 다시 좁히지 않는다.
			await list.reply(200, { items: [alert(1, rolled(19, 0))], next_cursor: null, group: "src_ip=10.0.0.3" });
			assert.deepEqual([keys().length, $("#alert-groups-find").val()], [10, ""]);
		});

		QUnit.test("최근에 더해진 순으로 되돌린 뒤에는 목록을 더 읽어도 찾던 그룹으로 다시 좁히지 않는다", async function (assert) {
			const summary = rolled(12, 10);
			await (await start("#/alerts?group=src_ip%3D10.0.0.3&id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: "c", group: "src_ip=10.0.0.3" });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal(keys().length, 1);
			button("최근에 더해진 순으로 보기").trigger("click");
			assert.equal(keys().length, 10);
			button("더 보기").trigger("click");
			await take("GET /api/v1/alerts").reply(200, { items: [alert(2)], next_cursor: null, group: "src_ip=10.0.0.3" });
			assert.deepEqual([keys().length, $("#alert-groups-find").val()], [10, ""]);
		});

		QUnit.test("주소로 연 상세에서 메모를 쓰는 중에 목록이 늦게 오면 좁히기만 하고 자리를 옮기지 않는다", async function (assert) {
			const open = async function (writing) {
				await visit("#/blank");
				const list = await start("#/alerts?group=src_ip%3D10.0.0.3&id=a1");
				await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(12, 0), groups: groups(12) }));
				await take("GET /api/v1/rules/" + RULE).reply(200, rule());
				$(drawer()).css({ display: "block", position: "static", height: "40px", overflow: "auto" }).scrollTop(0);
				if (writing) type("note", "쓰던 메모");
				drawer().scrollTop = 0;
				await list.reply(200, { items: [alert(1, rolled(12, 0))], next_cursor: null, group: "src_ip=10.0.0.3" });
				const at = drawer().scrollTop;
				$(drawer()).removeAttr("style");
				return [keys().length, at > 0];
			};
			assert.deepEqual(await open(false), [1, true], "쓰지 않고 있으면 그룹 목록으로 간다");
			assert.deepEqual(await open(true), [1, false], "쓰는 중이면 그대로 둔다");
			type("note", "");
		});

		QUnit.test("새 그룹 확인이 실패하면 버튼을 다시 누를 수 있다", async function (assert) {
			await openRolled(12, 10);
			$("#alert-confirm").trigger("click");
			assert.true($("#alert-confirm").prop("disabled"), "보내는 동안에는 꺼진다");
			await take("PATCH /api/v1/alerts/a1/status").reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			assert.deepEqual([$("#alert-confirm").length, $("#alert-confirm").prop("disabled")], [1, false]);
			assert.equal($("#alert-state .error-box strong").text().split(":")[0], "새 그룹이 확인되었는지 알 수 없음", "상태 변경의 글이 아니다. PATCH의 500은 결과를 모른다");
			$("#alert-confirm").trigger("click");
			const again = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(again.body, { status: "investigating", group_count: 12 });
			await again.reply(200, alert(1, rolled(12, 12))); // 보내는 중인 채로 끝내면 다음 시험의 버튼이 꺼져 있다.
			await takeSummary();
		});

		QUnit.test("그룹 조건이 거부된 뒤에도 앞의 목록에서 열면 그 목록이 찾던 그룹으로 좁혀진다", async function (assert) {
			await (await start("#/alerts?group=src_ip%3D10.0.0.3")).reply(200, { items: [alert(1, rolled(12, 0))], next_cursor: null, group: "src_ip=10.0.0.3" });
			assert.equal(await search("10.0.0.3"), null);
			assert.equal($("#alerts-list .alert-match").text(), "src_ip=10.0.0.3 포함");
			await (await openRow()).reply(200, detail({ ...rolled(12, 0), groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual(keys(), ["src_ip=10.0.0.3"]);
			assert.equal(network.count(), 0, "목록을 다시 묻지 않는다");
		});

		QUnit.test("주소로 연 상세를 읽지 못해 다시 시도해도 목록에서 찾은 그룹으로 좁혀진다", async function (assert) {
			const list = await start("#/alerts?group=src_ip%3D10.0.0.3&id=a1");
			await take("GET /api/v1/alerts/a1").reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			await list.reply(200, { items: [alert(1, rolled(12, 0))], next_cursor: null, group: "src_ip=10.0.0.3" });
			button("다시 시도").trigger("click");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(12, 0), groups: groups(12) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([keys(), $("#alert-groups-find").val()], [["src_ip=10.0.0.3"], "src_ip=10.0.0.3"]);
		});

		QUnit.test("값으로 찾기에 쓰는 중에 상세를 다시 읽으면 focus는 누를 수 없는 글에 있다가 입력란으로 돌아온다", async function (assert) {
			await openRolled(17, 0);
			$("#alert-groups-find").trigger("focus").val("0.0.1").trigger("input");
			await visit("#/alerts?id=a1&severity=4"); // 조건이 바뀌어 상세를 다시 읽는다.
			const list = take("GET /api/v1/alerts");
			const temp = document.activeElement;
			assert.deepEqual([temp.getAttribute("role"), temp.tagName, drawer().contains(temp)], ["status", "P", true], "body로 가면 Esc가 듣지 않고, 버튼이면 치던 Enter가 누른다");
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(17, 0), groups: groups(17) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.deepEqual([document.activeElement.id, $("#alert-groups-find").val(), keys().length], ["alert-groups-find", "0.0.1", 9]);
			await list.reply(200, { items: [alert(1, rolled(17, 0))], next_cursor: null });
			// 읽지 못하면 돌려줄 입력란이 없다. 닫을 수 있는 곳에 둔다.
			$("#alert-groups-find").trigger("focus");
			await visit("#/alerts?id=a1&severity=3");
			take("GET /api/v1/alerts").reply(200, { items: [alert(1, rolled(17, 0))], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(500, { code: "internal", message: "m", details: {}, request_id: "r" });
			assert.equal(document.activeElement.id, "alert-close");
		});

		QUnit.test("그룹 목록의 상자는 규칙이 늦게 와 다시 그릴 때 자리와 focus를 지키고, 찾거나 순서를 바꾸면 맨 위에서 시작한다", async function (assert) {
			const $style = $("<style>").text(".groups-all { max-height: 40px; overflow-y: auto; }").appendTo("head");
			try {
				const summary = rolled(40, 10);
				await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: null });
				await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: groups(40) }));
				const box = function () { return $("#alert-groups-list .groups")[0]; };
				$("#alert-confirm").trigger("focus");
				box().scrollTop = 30; // focus가 상자를 움직인 뒤에 둔다.
				await take("GET /api/v1/rules/" + RULE).reply(200, rule());
				assert.deepEqual([box().scrollTop, document.activeElement.id], [30, "alert-confirm"], "규칙이 와도 그대로");
				// 찾은 결과 40개도 상자에 든다. 앞의 자리를 물려받지 않는다.
				$("#alert-groups-find").val("0.0.").trigger("input");
				assert.deepEqual([keys().length, box().scrollTop], [40, 0], "다른 목록이므로 맨 위");
				box().scrollTop = 30;
				$("#alert-groups-order").val("events").trigger("change");
				assert.deepEqual([keys().length, box().scrollTop], [40, 0]);
			} finally {
				$style.remove();
			}
		});

		QUnit.test("그룹 목록은 10줄을 넘으면 스크롤 상자에 그리고, 찾은 결과는 자르지 않으며, 찾는 값을 지워도 입력란이 남는다", async function (assert) {
			await openRolled(40, 10);
			assert.deepEqual([keys().length, $("#alert-groups-list .groups").hasClass("groups-all"), $("#alert-groups-list .groups").attr("tabindex")], [30, true, "0"], "새 그룹 30개는 상자 안에 모두");
			assert.equal($("#alert-groups-list .groups > li").index($(".groups-mark")), 30, "금과 확인은 상자 안, 새 그룹의 끝");
			assert.equal($(".groups-mark #alert-confirm").length, 1);
			$("#alert-groups-find").val("0.0.").trigger("input");
			assert.deepEqual([keys().length, $("#alert-groups-list .groups").hasClass("groups-all"), $("#alert-groups-toggle").length], [40, true, 0], "찾은 결과는 모두 보인다");
			// 찾는 중에 "아래 목록으로"는 처음 순서로 되돌리고 새 그룹의 첫 줄로 간다.
			$("#alert-groups-order").val("events").trigger("change");
			button("아래 목록으로").trigger("click");
			assert.deepEqual([$("#alert-groups-find").val(), $("#alert-groups-order").val()], ["", "added"]);
			assert.equal(document.activeElement, $("#alert-groups-list li.new")[0]);

			// 그룹이 10개 이하이면 도구가 없다. 목록에서 찾은 값으로 열려 보였으면, 값을 지워도 입력란이 남아 이어 칠 수 있다.
			await visit("#/blank");
			await openRolled(5, 0, {}, undefined, "#/alerts?group=src_ip%3D10.0.0.3&id=a1");
			$("#alert-groups-find").trigger("focus").val("").trigger("input");
			assert.deepEqual([keys().length, $("#alert-groups-tools").prop("hidden"), document.activeElement.id, $("#alert-groups-list .groups").hasClass("groups-all")], [5, false, "alert-groups-find", false]);
		});

		QUnit.test("규칙이 늦게 와 그룹 목록을 다시 그려도 focus가 같은 그룹에 남는다", async function (assert) {
			const summary = rolled(40, 10);
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: groups(40) }));
			const $link = $("#alert-groups-list .groups").find("li").eq(3).find("a").trigger("focus"), href = $link.attr("href");
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			const $now = $("#alert-groups-list li").eq(3).find("a");
			assert.notEqual($now.attr("href"), href, "링크는 규칙의 검색식을 얻었다");
			assert.equal(document.activeElement, $now[0]);
		});

		QUnit.test("상태를 바꾸는 동안 값으로 찾기에 쓰고 있으면 focus를 가져가지 않는다", async function (assert) {
			await openRolled(17, 0, { status: "open" });
			button("조사 중으로 변경").trigger("click");
			$("#alert-groups-find").trigger("focus").val("0.0.1").trigger("input");
			await take("PATCH /api/v1/alerts/a1/status").reply(200, alert(1, rolled(17, 17)));
			await takeSummary();
			assert.equal(document.activeElement.id, "alert-groups-find");
		});

		QUnit.test("묶음 Alert의 관련 이벤트 검색은 근거가 first_seen보다 이르면 거기부터 찾는다", async function (assert) {
			const summary = rolled(3, 0, { first_seen: "2026-12-24T01:00:00Z", last_seen: "2026-12-24T01:04:00Z" });
			await (await start("#/alerts?id=a1")).reply(200, { items: [alert(1, summary)], next_cursor: null });
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...summary, groups: groups(3), evidence: { events: [{ ...detail().evidence.events[0], timestamp: "2026-12-24T00:58:30Z" }], missing_event_ids: [], error: null } }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal(target($("#alert-related a")[0])[1].from, "2026-12-24T00:58:30.000Z");
		});

		QUnit.test("다른 곳에서 상태를 바꾼 409는 지금처럼 다시 읽고, 닫지 못한 것을 상세를 닫은 뒤에 알면 알림으로 남긴다", async function (assert) {
			await openRolled(3, 0, { status: "open" });
			button("조사 중으로 변경").trigger("click");
			const request = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(request.body, { status: "investigating", group_count: 3 });
			await request.reply(409, { code: "invalid_transition", message: "m", details: {}, request_id: "r" });
			await takeSummary();
			await take("GET /api/v1/alerts/a1").reply(200, detail({ ...rolled(3, 3, { status: "closed" }), groups: groups(3) }));
			await take("GET /api/v1/rules/" + RULE).reply(200, rule());
			assert.equal($("#alert-notice").text(), "상태를 바꾸지 않았습니다. 다른 곳에서 먼저 바뀌어 지금 상태를 다시 읽었습니다.");
			assert.equal($("#alert-state .alert-grown").length, 0);

			// 다시 열기도 본 수를 보낸다.
			button("조사 중으로 변경").trigger("click");
			const reopen = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(reopen.body, { status: "investigating", group_count: 3 });
			await reopen.reply(200, alert(1, rolled(3, 3)));
			await takeSummary();
			button("닫힘으로 변경").trigger("click");
			const close = take("PATCH /api/v1/alerts/a1/status");
			$("#alert-close").trigger("click");
			await hashChanged();
			await close.reply(409, { code: "groups_changed", message: "m", request_id: "r",
				details: { alert: alert(1, rolled(4, 3, { title: "묶음: src_ip 4개" })), groups: [group(4)] } });
			await takeSummary();
			assert.equal($("#app-reports strong").text(), "닫지 않았습니다. 누르는 사이 그룹 1개가 더해졌습니다 (3개 → 4개)");
			assert.deepEqual([$("#alerts-list li").first().children(".number").text(), $("#alerts-list .alert-new").first().text()], ["그룹 4개", "＋ 새 그룹 1개"]);
			$("#app-reports button").trigger("click");
		});

		QUnit.test("보통 Alert의 상태 요청과 상세는 지금과 같다", async function (assert) {
			await openDetail({ group_count: 0, confirmed_group_count: 0 });
			assert.equal($("#alert-groups, #alert-groups-note, #alert-sum").length, 0);
			assert.deepEqual(texts($("#alert-body > dl > dt")), ["Alert 심각도", "규칙", "그룹", "최초 탐지", "최근 탐지", "이벤트 수", "만든 시각"]);
			assert.equal(target($("#alert-related a"))[1].q, "action=failure src_ip=10.0.0.8");
			button("조사 중으로 변경").trigger("click");
			const request = take("PATCH /api/v1/alerts/a1/status");
			assert.deepEqual(request.body, { status: "investigating" }, "group_count를 보내지 않는다. 서버가 보통 Alert에는 400을 준다");
			await request.reply(200, alert(1, { status: "investigating" }));
			await takeSummary();
		});
	});
});
