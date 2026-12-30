QUnit.module("overview.js", function (hooks) {
	const HTML = "<img src=x onerror=alert(1)>";
	const FROM = "2026-12-23T03:00:00Z", TO = "2026-12-24T03:00:00Z";
	const DATE = "Thu, 24 Dec 2026 02:59:30 GMT";
	const LATER = "Thu, 24 Dec 2026 03:00:00 GMT";
	const HOUR = 3600 * 1000;
	const time = MiniSIEM.format.range;

	let hidden = false;
	hooks.before(function () { Object.defineProperty(document, "hidden", { configurable: true, get: function () { return hidden; } }); });
	hooks.after(function () { delete document.hidden; });
	hooks.afterEach(async function (assert) {
		hidden = false;
		await visit("#/blank");
		assert.equal(network.count(), 0, "확인하지 않은 요청이 없음");
		assert.equal(timers.size, 2, "주기는 상태 확인과 요약 하나씩이다");
	});

	function setHidden(value) {
		hidden = value;
		document.dispatchEvent(new Event("visibilitychange"));
	}

	// ---- 응답 ----

	function alert(i, fields) {
		return { id: "a" + i, rule_name: "r", severity: 4, status: "open", title: "Alert " + i, event_count: 5, created_at: "2026-12-24T02:00:00.5Z", ...fields };
	}

	function events(fields) {
		return {
			total: 1234, last_15m: 31, last_15m_from: "2026-12-24T02:44:30.123Z", last_15m_to: "2026-12-24T02:59:30.123Z", last_ingested_at: "2026-12-24T02:59:18.5Z",
			histogram: { interval_seconds: 43200, buckets: [
				{ start: "2026-12-23T00:00:00Z", count: 1000 }, { start: "2026-12-23T12:00:00Z", count: 0 }, { start: "2026-12-24T00:00:00Z", count: 234 }] },
			severity: [{ value: 2, count: 1200 }, { value: 5, count: 34 }], source_type: [{ value: "auth", count: 1234 }],
			src_ip: [{ value: null, count: 1000 }, { value: "10.0.0.8", count: 234 }], username: [{ value: "", count: 1000 }, { value: HTML, count: 234 }],
			error: null, ...fields,
		};
	}

	function alerts(fields) {
		return { open: 3, severity: [{ value: 5, count: 1 }, { value: 4, count: 2 }], recent: [alert(1), alert(2, { status: "closed", title: HTML })], error: null, ...fields };
	}

	const EMPTY = { total: 0, last_15m: 0, last_ingested_at: null, severity: [], source_type: [], src_ip: [], username: [],
		histogram: { interval_seconds: 43200, buckets: [{ start: FROM, count: 0 }] } };

	function down(code) { return { error: { code: code, message: "서버의 문구 " + code } }; }

	function reply(request, body, date) {
		return request.reply(200, { from: FROM, to: TO, events: events(), alerts: alerts(), ...body }, "Date: " + (date || DATE));
	}

	// ---- 요청 ----

	function takeSummary() {
		const request = network.take();
		if (!request.name.startsWith("GET /api/v1/dashboard/summary?")) throw new Error("요약 요청이 아님: " + request.name);
		return request;
	}

	function spanOf(request) {
		const params = new URLSearchParams(request.name.split("?")[1]);
		return new Date(params.get("to")) - new Date(params.get("from"));
	}

	async function open(body) {
		await visit("#/overview");
		await reply(takeSummary(), body);
		// 응답의 Date가 고정이라 처음에는 브라우저의 시계가 틀린 것으로 보고 다시 읽는다.
		if (network.count()) await reply(takeSummary(), body);
	}

	// 주기가 돌아온 것과 같다. 상태 확인에는 바로 답하고 요약 요청을 돌려준다.
	async function next() {
		tick();
		await network.take().reply(200, { status: "ok" });
		return takeSummary();
	}

	// ---- 화면 ----

	function text(selector) { return $(selector).text(); }
	function texts($all) { return $all.map(function () { return $(this).text(); }).get(); }
	function body(section) { return $("#overview-" + section + " .overview-body"); }
	function figures(section) { return texts(body(section).find(".figures a")); }
	function field(name) { return $("[data-field=" + name + "]"); }
	function target(link) {
		const [path, query] = $(link).attr("href").split("?");
		return [path, Object.fromEntries(new URLSearchParams(query))];
	}

	QUnit.test("조사 중인 Alert에 새 그룹이 있으면 한 줄로 알리고, 최근 Alert의 묶음 Alert는 그룹 수를 적는다", async function (assert) {
		await open();
		const $line = $("#overview-alerts .new-groups");
		assert.true($line.prop("hidden"), "서버가 값을 주지 않거나 0건이면 줄이 없다");
		assert.true(text(".recent-alerts li:first").includes("이벤트 "), "보통 Alert는 지금과 같다");
		await reply(await next(), { alerts: alerts({ investigating_new_groups: 1, recent: [alert(1, { group_count: 17, event_count: 155 }), alert(2)] }) });
		assert.false($line.prop("hidden"));
		assert.equal($line.text(), "＋ 조사 중인 Alert 1건에 새 그룹이 있습니다 확인한 뒤에 더해진 그룹");
		assert.deepEqual(target($line.children("a")[0]), ["#/alerts", { status: "investigating" }]);
		assert.equal($(".recent-alerts li:first .number").text(), "그룹 17개");
		assert.true($(".recent-alerts li:last .number").text().startsWith("이벤트 "));
		// 수가 바뀌면 글만 바뀌고 focus가 남는다. 0건이 되면 사라진다.
		$line.children("a").trigger("focus");
		await reply(await next(), { alerts: alerts({ investigating_new_groups: 1234 }) });
		assert.equal($line.find("b").text(), "＋ 조사 중인 Alert 1,234건에 새 그룹이 있습니다");
		assert.equal(document.activeElement, $line.children("a")[0]);
		await reply(await next(), { alerts: alerts({ investigating_new_groups: 0 }) });
		assert.true($line.prop("hidden"));
	});

	QUnit.test("값과 분포를 보여 주고, 로그 값은 글자 그대로 넣는다", async function (assert) {
		await open();
		assert.deepEqual(figures("alerts"), ["열린 Alert 3건", "5 치명 1건", "4 높음 2건", "3 보통 0건", "2 낮음 0건", "1 정보 0건"]);
		assert.deepEqual(figures("events"), ["최근 15분 31건", "구간 전체 1,234건"]);
		assert.deepEqual(texts($(".recent-alerts a")), ["Alert 1", HTML]);
		assert.true(text(".recent-alerts li:first").includes("열림"));
		assert.true(text(".recent-alerts li:last").includes("닫힘"));
		assert.deepEqual($(".recent-alerts .alert-status").map(function () { return this.className; }).get(),
			["alert-status status-open", "alert-status status-closed"]);
		assert.deepEqual(texts(field("severity").find("a")), ["5 치명", "2 낮음"], "심각도가 높은 순서다");
		assert.deepEqual(texts(field("source_type").find("li")), ["auth1,234"]);
		assert.deepEqual(texts(field("username").find("a")), [HTML, "(값 없음)"], "값이 없는 줄은 건수가 많아도 맨 아래다");
		assert.deepEqual(field("username").find("li").map(function () { return this.className; }).get(), ["", "absent"]);
		assert.deepEqual(texts($("#app-root h2")), ["Alert 고른 구간과 관계없이 지금의 값", "이벤트 고른 구간의 값"]);
		assert.equal($(".histogram-bars > div").length, 3);
		assert.equal($("#app-root img").length, 0);
		assert.equal(text("#overview-status"), time(Date.parse(DATE)) + " 기준 · 30초마다 갱신");
		assert.true(text("#time-range").startsWith(time(FROM, TO)));
		assert.equal($("#app-root .error-box, #app-root .empty:not([hidden]), #app-root .note:not([hidden])").length, 0);
	});

	QUnit.test("열린 Alert가 0건인 단계는 조용한 표시이고, 건수가 생기면 표시가 돌아온다", async function (assert) {
		await open();
		const zero = function () { return texts(body("alerts").find(".figures .severity.zero")); };
		assert.deepEqual(zero(), ["3 보통", "2 낮음", "1 정보"]);
		assert.equal($(".recent-alerts .severity.zero, [data-field] .severity.zero").length, 0, "수치 줄에만 쓴다");
		const link = body("alerts").find(".figures a").eq(1).trigger("focus")[0];
		await reply(await next(), { alerts: alerts({ severity: [{ value: 3, count: 4 }] }) });
		assert.deepEqual(zero(), ["5 치명", "4 높음", "2 낮음", "1 정보"]);
		assert.equal(document.activeElement, link, "focus가 있던 수치도 그 자리에서 바뀐다");
		assert.equal($(link).text(), "5 치명 0건");
	});

	QUnit.test("누르면 응답의 구간과 같은 조건의 검색으로 간다", async function (assert) {
		await open();
		assert.deepEqual(target(field("severity").find("a")[0]), ["#/search", { q: "severity=5", from: FROM, to: TO }]);
		assert.deepEqual(target(field("src_ip").find("a")[1]), ["#/search", { q: 'src_ip=""', from: FROM, to: TO }]);
		assert.deepEqual(target(field("username").find("a")[0]), ["#/search", { q: 'username="' + HTML + '"', from: FROM, to: TO }]);
		const [recent, total] = body("events").find(".figures a").get();
		assert.deepEqual(target(recent), ["#/search", { q: "", from: "2026-12-24T02:44:30.123Z", to: "2026-12-24T02:59:30.123Z" }], "서버가 센 구간 그대로");
		assert.deepEqual(target(total), ["#/search", { q: "", from: FROM, to: TO }]);
		assert.deepEqual(target(body("alerts").find(".figures a")[1]), ["#/alerts", { status: "open", severity: "5" }]);
		assert.deepEqual(target($(".recent-alerts a")[0]), ["#/alerts", { id: "a1" }]);
	});

	QUnit.test.each("막대는 요약한 구간 안에서만 검색한다", {
		"첫 막대는 요약의 시작부터": ["Home", "2026-12-23T03:00:00.000Z", "2026-12-23T12:00:00.000Z"],
		"마지막 막대는 요약의 끝까지": ["End", "2026-12-24T00:00:00.000Z", "2026-12-24T03:00:00.000Z"],
	}, async function (assert, [key, from, to]) {
		await open();
		const $bars = $(".histogram-bars").trigger("focus").trigger($.Event("keydown", { key: key }));
		const changed = hashChanged();
		$bars.trigger($.Event("keydown", { key: "Enter" }));
		await changed;
		const { name, body } = network.take();
		assert.deepEqual([name, body.query, body.from, body.to], ["POST /api/v1/events/search", "", from, to]);
	});

	QUnit.test("터치는 처음 누르면 건수를 보여 주고 다시 누르면 검색한다", async function (assert) {
		await open();
		const bar = $(".histogram-bars > div")[0];
		const tap = function () {
			bar.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" }));
			bar.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
			bar.dispatchEvent(new PointerEvent("click", { bubbles: true, pointerType: "touch" }));
		};
		tap();
		assert.equal(location.hash, "#/overview");
		assert.equal(text(".histogram-readout"), time(FROM, "2026-12-23T12:00:00Z") + " · 1,000건 · 부분 구간(12시간 중 9시간)", "센 구간은 요약의 시작부터다");
		const changed = hashChanged();
		tap();
		await changed;
		assert.equal(network.take().name, "POST /api/v1/events/search");
	});

	QUnit.test("조건으로 만들 수 없는 값은 누를 수 없다", async function (assert) {
		await open({ events: events({ username: [{ value: "a".repeat(5000), count: 1 }] }) });
		assert.equal(field("username").find("a").length, 0);
		assert.equal(field("username").find(".value").text().length, 301);
	});

	QUnit.test("구간은 주소를 따르고, 바꾸는 동안 이전 구간의 값은 누를 수 없다", async function (assert) {
		await open();
		const range = async function (hash) {
			await visit(hash);
			const request = takeSummary();
			assert.true($("#overview-events").prop("inert"));
			assert.false($("#overview-alerts").prop("inert"));
			await reply(request);
			assert.false($("#overview-events").prop("inert"));
			return [spanOf(request) / HOUR, $("#overview-range").val()];
		};
		assert.deepEqual(await range("#/overview?range=1h"), [1, "1h"]);
		assert.deepEqual(await range("#/overview?range=toString"), [24, "24h"]);
		const changed = hashChanged();
		$("#overview-range").val("30d").trigger("change");
		await changed;
		assert.equal(location.hash, "#/overview?range=30d");
		const request = takeSummary();
		assert.equal(spanOf(request), 720 * HOUR, "분에 맞춰도 30일을 넘지 않는다");
		// 새 구간을 읽지 못하면 이전 구간의 값을 새 구간의 값처럼 두지 않는다.
		await reply(request, { events: down("search_failed") });
		assert.true(body("events").prop("hidden"));
		assert.false(body("alerts").prop("hidden"));
		assert.equal(text("#time-range"), "");
	});

	QUnit.test("이벤트만 처음부터 실패하면 0이 아니라 실패로 보인다", async function (assert) {
		await open({ events: down("search_failed") });
		assert.true(body("events").prop("hidden"));
		assert.true(text("#overview-events .error-box").startsWith("이벤트를 읽지 못함서버의 문구 search_failed"));
		assert.true(text("#overview-events > .note").includes("보여 줄 값이 없습니다"));
		assert.equal(figures("alerts")[0], "열린 Alert 3건");
		assert.equal($("#app-root .error-box").length, 1);
		assert.equal(text("#open-alerts"), "열린 Alert 3건");
	});

	QUnit.test("Alert만 처음부터 실패하면 0이 아니라 실패로 보인다", async function (assert) {
		await open({ alerts: down("alert_store_failed") });
		assert.true(body("alerts").prop("hidden"));
		assert.true(text("#overview-alerts .error-box").startsWith("Alert를 읽지 못함서버의 문구 alert_store_failed"));
		assert.false(body("events").prop("hidden"));
		assert.equal($("#app-root .error-box").length, 1);
		assert.true(text("#ingest-status").startsWith("정상"));
	});

	QUnit.test.each("갱신에 실패한 쪽만 이전 값과 그 시각을 남긴다", {
		이벤트: ["events", "alerts", "#ingest-status", { events: down("too_many_requests"), alerts: alerts({ open: 9 }) }],
		Alert: ["alerts", "events", "#open-alerts", { alerts: down("alert_store_failed"), events: events({ total: 9 }) }],
	}, async function (assert, [failed, other, top, response]) {
		await open();
		const before = figures(failed);
		await reply(await next(), response, LATER);
		assert.deepEqual(figures(failed), before);
		assert.true(text("#overview-" + failed + " > .note").includes(time(Date.parse(DATE)) + "의 값"));
		assert.true(figures(other).join().includes(" 9건"));
		assert.true($("#overview-" + other + " > .note").prop("hidden"));
		assert.true(text(top).includes("갱신 못 함 · " + time(Date.parse(DATE))), text(top));

		await reply(await next(), {}, LATER);
		assert.equal($("#app-root .error-box").length, 0, "다시 읽으면 오류가 사라진다");
		assert.false((text("#ingest-status") + text("#open-alerts")).includes("갱신 못 함"));
	});

	QUnit.test("전체가 실패하면 한 번만 알리고 이전 값을 남긴다. 처음이면 값이 없다", async function (assert) {
		await visit("#/overview");
		await takeSummary().reply(0, "");
		assert.true(body("events").prop("hidden") && body("alerts").prop("hidden"));
		assert.equal($("#app-root .error-box").length, 1);
		assert.true(text("#overview-error").includes("연결 끊김"));

		$("#overview-error button").trigger("click");
		await reply(takeSummary());
		assert.equal($("#app-root .error-box").length, 0);
		const broken = function (id) { return { code: "internal_error", message: "m", details: {}, request_id: id }; };
		await (await next()).reply(500, broken("r1"));
		assert.deepEqual([figures("events")[1], figures("alerts")[0]], ["구간 전체 1,234건", "열린 Alert 3건"]);
		assert.equal($("#app-root > section > .note:not([hidden])").length, 2);

		// 같은 오류가 이어지면 다시 넣지 않는다. 버튼의 focus가 남고 화면 낭독기가 되풀이하지 않는다.
		const button = $("#overview-error button").trigger("focus")[0];
		await (await next()).reply(500, broken("r2"));
		assert.equal(document.activeElement, button);
		await reply(await next());
		assert.equal(document.activeElement.id, "overview-status", "버튼이 사라지면 상태로 옮긴다");
	});

	QUnit.test("데이터가 없는 것은 실패와 구분한다", async function (assert) {
		await open({ events: events(EMPTY), alerts: alerts({ open: 0, severity: [], recent: [] }) });
		assert.deepEqual(figures("events"), ["최근 15분 0건", "구간 전체 0건"]);
		assert.equal(figures("alerts")[0], "열린 Alert 0건");
		assert.true(text("#overview-events .empty").startsWith("저장된 이벤트가 없습니다"));
		assert.false($("#overview-alerts .empty").prop("hidden"));
		assert.true($(".overview-detail").prop("hidden"));
		assert.equal($("#app-root .error-box").length, 0);
		assert.equal(text("#ingest-status"), "저장된 이벤트 없음");
		await reply(await next(), { events: events({ ...EMPTY, last_ingested_at: "2026-12-24T02:00:00Z" }) });
		assert.true(text("#overview-events .empty").startsWith("이 구간에"));
	});

	QUnit.test("끝나지 않은 요청이 있으면 다시 부르지 않고, 끝나면 다음 주기에 부른다", async function (assert) {
		await open();
		assert.equal([...timers.values()][0].ms, 30000);
		tick();
		tick();
		setHidden(false);
		assert.equal(network.count(), 2, "상태와 요약 하나씩");
		await network.take().reply(200, { status: "ok" });
		await reply(takeSummary());
		assert.equal(network.count(), 0);
		await reply(await next());
	});

	QUnit.test("탭이 보이지 않으면 멈추고, 돌아오면 바로 갱신한다", async function (assert) {
		await open();
		setHidden(true);
		tick();
		await visit("#/overview?range=1h");
		assert.equal(network.count(), 0);
		setHidden(false);
		await network.take().reply(200, { status: "ok" });
		const request = takeSummary();
		assert.equal(spanOf(request), HOUR);
		await reply(request);
	});

	QUnit.test("늦게 온 이전 응답은 새 값을 덮지 않고, 화면을 떠나면 취소한다", async function (assert) {
		await visit("#/overview?range=4h");
		const first = takeSummary();
		await visit("#/overview?range=1h");
		assert.true(first.aborted);
		const second = takeSummary();
		await reply(first, { events: events({ total: 7 }) });
		assert.true($("#overview-events").prop("inert"), "아직 기다린다");
		await reply(second, { events: events({ total: 1 }) });
		await reply(first, { events: events({ total: 7 }) });
		assert.equal(figures("events")[1], "구간 전체 1건");

		const leaving = await next();
		await visit("#/blank");
		assert.true(leaving.aborted);
		const header = takeSummary();
		assert.equal(spanOf(header), HOUR / 4, "상단이 쓸 짧은 구간");
		await reply(header, { alerts: alerts({ open: 8 }) });
		await reply(leaving);
		assert.equal(text("#open-alerts"), "열린 Alert 8건");
	});

	QUnit.test("갱신해도 focus가 있는 줄은 같은 요소로 남고 값만 바뀐다", async function (assert) {
		await open();
		const link = field("src_ip").find("a").first().trigger("focus")[0];
		await reply(await next(), { from: "2026-12-23T03:01:00Z",
			events: events({ src_ip: [{ value: "10.0.0.8", count: 5000 }, { value: "10.0.0.9", count: 7 }, { value: null, count: 1 }] }) });
		assert.equal(document.activeElement, link);
		assert.deepEqual(texts(field("src_ip").find("li")), ["10.0.0.85,000", "10.0.0.97", "(값 없음)1"]);
		assert.equal(target(link)[1].from, "2026-12-23T03:01:00Z");

		// 목록에서 빠지거나 0건이 되어도 focus가 떠날 때까지 남는다.
		await reply(await next(), { events: events({ src_ip: [{ value: "10.0.0.9", count: 7 }] }) });
		assert.equal(document.activeElement, link);
		assert.deepEqual(texts(field("src_ip").find("li")), ["10.0.0.97", "10.0.0.8목록에서 빠짐"]);
		await reply(await next(), { events: events(EMPTY) });
		assert.equal(document.activeElement, link);
		assert.false($(".overview-detail").prop("hidden"));
		assert.true(text(".histogram-readout").includes("최대 0건"));
		link.blur();
		await reply(await next());
		assert.deepEqual(texts(field("src_ip").find("li")), ["10.0.0.8234", "(값 없음)1,000"]);

		const figure = body("alerts").find(".figures a").first().trigger("focus")[0];
		await reply(await next(), { alerts: alerts({ open: 4 }) });
		assert.equal(document.activeElement, figure);
		assert.equal($(figure).text(), "열린 Alert 4건");

		const recent = $(".recent-alerts a").last().trigger("focus")[0];
		await reply(await next(), { alerts: alerts({ recent: [alert(3), alert(2, { title: HTML })] }) });
		assert.equal(document.activeElement, recent);
		assert.true($(".recent-alerts li").last().text().includes("열림"));
	});

	function selectText(node) {
		const range = document.createRange();
		range.selectNodeContents(node);
		getSelection().removeAllRanges();
		getSelection().addRange(range);
	}

	QUnit.test("갱신해도 목록에서 선택한 글자가 풀리지 않는다", async function (assert) {
		await open();
		const row = field("src_ip").find("li").first()[0];
		const changed = { from: "2026-12-23T03:01:00Z", events: events({ src_ip: [{ value: "10.0.0.9", count: 7 }], username: [{ value: "kim", count: 9 }] }) };
		selectText(row.querySelector("a"));
		await reply(await next());
		assert.equal(getSelection().toString(), "10.0.0.8");

		// 값이 달라졌으면 선택한 글자가 있는 목록만 그대로 둔다.
		await reply(await next(), changed);
		assert.equal(getSelection().toString(), "10.0.0.8");
		assert.equal(field("src_ip").find("li").first()[0], row);
		assert.deepEqual(texts(field("username").find("li")), ["kim9"]);
		getSelection().collapse(row); // 눌러서 커서만 있는 것은 선택이 아니다.
		await reply(await next(), changed);
		assert.deepEqual(texts(field("src_ip").find("li")), ["10.0.0.97"]);

		// 구간을 바꾸면 이전 구간의 값이 남지 않는다.
		selectText(field("src_ip").find("a")[0]);
		await visit("#/overview?range=1h");
		await reply(takeSummary());
		assert.deepEqual(texts(field("src_ip").find("li")), ["10.0.0.8234", "(값 없음)1,000"]);
	});

	QUnit.test("값이 같으면 줄을 바꾸지 않는다", async function (assert) {
		await open();
		const rows = $("#app-root li").get();
		await reply(await next());
		assert.deepEqual($("#app-root li").get().map(function (row, i) { return row === rows[i]; }), rows.map(function () { return true; }));
	});

	QUnit.test("상단의 요청이 진행 중이어도 다시 시도하면 바로 다시 읽는다", async function (assert) {
		await visit("#/overview?range=30d");
		await reply(takeSummary(), { events: down("search_timeout") });
		const header = takeSummary();
		$("#overview-events .error-box button").trigger("click");
		assert.true(header.aborted);
		assert.equal(network.count(), 1);
		const again = takeSummary();
		assert.equal(spanOf(again), 720 * HOUR);
		await reply(again);
		assert.true(text("#overview-status").endsWith("기준 · 30초마다 갱신"));
	});

	QUnit.test("화면을 옮겨도 상태 확인의 주기는 다시 재지 않는다", async function (assert) {
		await visit("#/blank");
		const before = new Map(timers);
		await open();
		const kept = [...before].filter(function ([id, timer]) { return timers.get(id) === timer; });
		assert.equal(kept.length, 1);
		kept[0][1].run();
		const health = network.take();
		assert.equal(health.name, "GET /api/v1/health");
		await health.reply(200, { status: "ok" });
	});

	QUnit.test("오래 멈췄다가 돌아오면 새 값이 올 때까지 이전 값을 지금의 상태로 보이지 않는다", async function (assert) {
		await open();
		const now = Date.now;
		const pass = function (ms) { Date.now = function () { return now() + ms; }; };
		try {
			pass(45 * 1000);
			const usual = await next();
			assert.true(text("#ingest-status").startsWith("정상"), "평소의 갱신에는 바뀌지 않는다");
			assert.true(text("#overview-status").endsWith("기준 · 30초마다 갱신"));
			await reply(usual);

			setHidden(true);
			pass(10 * 60 * 1000);
			setHidden(false);
			assert.equal(text("#ingest-status"), "확인 중");
			assert.true($("#ingest-status").hasClass("state-unknown"));
			assert.equal(text("#open-alerts"), "열린 Alert 확인 중");
			assert.equal(text("#overview-status"), "다시 읽는 중… 아래는 " + time(Date.parse(DATE)) + "의 값입니다.");
			await network.take().reply(200, { status: "ok" });
			await takeSummary().reply(0, "");
			assert.true(text("#ingest-status").startsWith("갱신 못 함 · " + time(Date.parse(DATE)) + "에 정상"), text("#ingest-status"));
			assert.true(text("#open-alerts").includes("갱신 못 함"));

			// 실패를 이미 알린 값은 갱신할 때마다 깜빡이지 않는다.
			const request = await next();
			assert.true(text("#ingest-status").startsWith("갱신 못 함"));
			await reply(request, {}, "Thu, 24 Dec 2026 03:09:30 GMT");
			assert.true(text("#ingest-status").startsWith("멈춤"));
		} finally {
			Date.now = now;
		}
	});

	QUnit.test("200이어도 둘 다 실패했으면 일부가 아니라 전체의 실패다", async function (assert) {
		await open({ events: down("search_failed"), alerts: down("alert_store_failed") });
		assert.equal(text("#overview-status"), "갱신하지 못했습니다. 30초마다 다시 읽습니다.");
		await reply(await next(), { events: down("search_failed") });
		assert.equal(text("#overview-status"), "일부를 갱신하지 못했습니다. 30초마다 다시 읽습니다.");
	});

	QUnit.test("갱신해도 읽던 막대가 남고, 화면 낭독기에는 옮길 때만 알린다", async function (assert) {
		await open();
		const $bars = $(".histogram-bars").trigger("focus").trigger($.Event("keydown", { key: "End" }));
		const said = $bars.attr("aria-valuetext");
		await reply(await next(), { from: "2026-12-23T15:00:00Z", to: "2026-12-24T15:00:00Z", events: events({ histogram: { interval_seconds: 43200, buckets: [
			{ start: "2026-12-23T12:00:00Z", count: 0 }, { start: "2026-12-24T00:00:00Z", count: 240 }, { start: "2026-12-24T12:00:00Z", count: 3 }] } }) });
		assert.equal(document.activeElement, $bars[0]);
		assert.equal(text(".histogram-readout"), time("2026-12-24T00:00:00Z", "2026-12-24T12:00:00Z") + " · 240건");
		assert.equal($bars.children(".selected").index(), 1);
		assert.equal($bars.attr("aria-valuetext"), said);
		$bars.trigger($.Event("keydown", { key: "ArrowRight" }));
		assert.equal($bars.attr("aria-valuetext"), time("2026-12-24T12:00:00Z", "2026-12-24T15:00:00Z") + " · 3건 · 부분 구간(12시간 중 3시간)", "낭독기에도 실제로 센 구간을 알린다");

		$bars.trigger("blur");
		let changes = 0;
		const observer = new MutationObserver(function (records) { changes += records.length; });
		$("#health-status, #app-root [role=alert], #app-root [role=status], #app-root [aria-live]").each(function () {
			observer.observe(this, { childList: true, characterData: true, subtree: true });
		});
		await reply(await next(), { events: events({ total: 1235 }) });
		assert.equal(figures("events")[1], "구간 전체 1,235건");
		observer.disconnect();
		assert.equal(changes, 0, "알림 영역은 그대로다");
	});

	const STALLED = { events: events({ last_ingested_at: "2026-12-24T02:47:30Z" }) };

	QUnit.test("갱신하지 못해도 마지막으로 읽은 값이 멈춤이면 띠를 내리지 않고 언제의 값인지 적는다", async function (assert) {
		const band = function () { return $("#ingest-band").prop("hidden") ? null : text("#ingest-band"); };
		const said = "수집 멈춤 마지막 이벤트가 12분 전에 들어왔습니다(기준 5분). 최근 구간의 건수와 탐지 결과가 실제보다 적을 수 있습니다.";
		await visit("#/blank");
		await reply(await next(), STALLED);
		assert.equal(band(), said);
		await (await next()).reply(0, "");
		assert.equal(text("#ingest-status"), "멈춤 · 갱신 못 함");
		assert.true($("#ingest-status").hasClass("state-warning"));
		assert.equal(band(), said + " 갱신 못 함 · " + time(Date.parse(DATE)) + "에 확인한 값");
		await reply(await next(), STALLED);
		assert.equal(band(), said);

		await reply(await next());
		await (await next()).reply(0, "");
		assert.true(text("#ingest-status").startsWith("갱신 못 함 · " + time(Date.parse(DATE)) + "에 정상"), "정상이던 값은 전처럼 적는다");
		assert.equal(band(), null, "모르는 것을 멈췄다고 하지 않는다");
		assert.equal(text("#ingest-band-text"), "");
		assert.deepEqual(MiniSIEM.ingest({ error: {} }), { state: "unknown" }, "한 번도 읽지 못했다");
		// 갱신에 실패한 값도 90초가 넘으면 오래된 값이다. 띠의 글은 실패가 먼저다.
		const stale = function (seconds) { return MiniSIEM.ingest({ data: { last_ingested_at: null }, at: MiniSIEM.api.now() - seconds * 1000, error: {} }); };
		assert.deepEqual([stale(60).failed, stale(60).old, stale(100).failed, stale(100).old], [true, false, true, true]);
		const now = Date.now;
		try {
			await reply(await next(), STALLED);
			await (await next()).reply(0, "");
			Date.now = function () { return now() + 10 * 60 * 1000; };
			await (await next()).reply(0, "");
			assert.true(text("#ingest-band-text").endsWith(" 갱신 못 함 · " + time(Date.parse(DATE)) + "에 확인한 값"), text("#ingest-band-text"));
		} finally {
			Date.now = now;
		}
	});

	QUnit.test("오래 멈췄다가 돌아오면 띠는 내리지 않고 언제의 값인지 적으며, 읽는 쪽에도 오래된 값이라고 알린다", async function (assert) {
		await visit("#/blank");
		await reply(await next(), STALLED);
		assert.false(MiniSIEM.ingest().old);
		const now = Date.now;
		try {
			setHidden(true);
			Date.now = function () { return now() + 10 * 60 * 1000; };
			setHidden(false);
			assert.equal(text("#ingest-status"), "확인 중");
			assert.false($("#ingest-band").prop("hidden"));
			assert.true(text("#ingest-band-text").endsWith("적을 수 있습니다. 다시 확인하는 중 · " + time(Date.parse(DATE)) + "에 확인한 값"), text("#ingest-band-text"));
			assert.deepEqual([MiniSIEM.ingest().state, MiniSIEM.ingest().old, MiniSIEM.ingest().failed], ["stalled", true, false]);
			await network.take().reply(200, { status: "ok" });
			await reply(takeSummary(), { events: events({ last_ingested_at: "2026-12-24T03:09:20Z" }) }, "Thu, 24 Dec 2026 03:09:30 GMT");
			assert.true($("#ingest-band").prop("hidden"));
			assert.equal(text("#ingest-change"), "수집이 다시 정상입니다.", "기억한 값은 그대로다");
			assert.false(MiniSIEM.ingest().old);
		} finally {
			Date.now = now;
		}
	});

	QUnit.test("수집 상태는 읽은 값이 정상과 멈춤 사이에서 바뀔 때만 알린다", async function (assert) {
		const said = function () { return text("#ingest-change"); };
		assert.equal($("#ingest-change").attr("role"), "status");
		assert.equal($("#ingest-band").closest("[role], [aria-live]").length, 0, "30초마다 바뀌는 띠는 읽히지 않는다");
		await visit("#/blank");
		await reply(await next());
		await reply(await next());
		assert.equal(said(), "");
		await reply(await next(), STALLED);
		assert.equal(said(), "수집이 멈췄습니다.");
		await reply(await next(), STALLED);
		assert.equal(said(), "", "같은 값은 다시 알리지 않는다");
		await (await next()).reply(0, "");
		assert.equal(said(), "", "읽지 못한 것은 바뀐 것이 아니다");
		await reply(await next(), STALLED);
		assert.equal(said(), "", "읽지 못한 뒤 같은 값으로 돌아왔다");
		await reply(await next());
		assert.equal(said(), "수집이 다시 정상입니다.");
		await reply(await next(), { events: events({ last_ingested_at: null }) });
		await reply(await next(), STALLED);
		assert.equal(said(), "", "이벤트가 없던 것은 정상이 아니다");
		await reply(await next());
	});

	QUnit.test("수집이 멈춘 동안 최근 15분의 이름 옆에 실제보다 적을 수 있다고 알린다", async function (assert) {
		const mark = function () { return body("events").find(".figures a").first().find("[role=img]"); };
		await open();
		assert.equal(mark().length, 0);
		await reply(await next(), STALLED);
		assert.equal(mark().attr("aria-label"), "수집이 멈춰 실제보다 적을 수 있습니다");
		assert.equal(mark().attr("title"), "수집이 멈춰 실제보다 적을 수 있습니다");
		assert.true(mark().hasClass("state-warning"));
		assert.true(figures("events")[0].endsWith("31건"), "수는 그대로 보인다");
		await reply(await next());
		assert.equal(mark().length, 0);
	});

	QUnit.test.each("수집 상태는 서버의 시각으로 정한다", {
		정상: ["2026-12-24T02:59:18.5Z", "정상 · 마지막 11초 전 (기준 5분)", "state-ok"],
		"기준과 같음": ["2026-12-24T02:54:30Z", "정상 · 마지막 5분 전 (기준 5분)", "state-ok"],
		"기준을 넘음": ["2026-12-24T02:54:29Z", "멈춤", "state-warning", "마지막 이벤트가 5분 전에 들어왔습니다(기준 5분)."],
		오래전: ["2026-12-20T02:00:00Z", "멈춤", "state-warning", "마지막 이벤트가 4일 전에 들어왔습니다(기준 5분)."],
		"초 아래를 버린 Date보다 늦음": ["2026-12-24T02:59:30.9Z", "정상 · 마지막 0초 전 (기준 5분)", "state-ok"],
		"이벤트 없음": [null, "저장된 이벤트 없음", "state-warning"],
	}, async function (assert, [at, want, state, band]) {
		await visit("#/blank");
		const request = await next();
		assert.equal(spanOf(request), HOUR / 4, "상단은 짧은 구간을 읽는다");
		await reply(request, { events: events({ last_ingested_at: at }) });
		assert.equal(text("#ingest-status"), want);
		assert.true($("#ingest-status").hasClass(state));
		// 멈춘 동안에는 마지막 이벤트의 때를 띠가 말한다. 정상이거나 이벤트가 없으면 띠가 없다.
		assert.equal($("#ingest-band").prop("hidden"), !band);
		assert.equal(text("#ingest-band-text"), band ? band + " 최근 구간의 건수와 탐지 결과가 실제보다 적을 수 있습니다." : "");
		assert.equal(text("#open-alerts"), "열린 Alert 3건");
	});

	QUnit.test("브라우저의 시계가 크게 틀렸으면 서버의 시각으로 다시 읽는다", async function (assert) {
		await visit("#/blank");
		const next25 = "Fri, 25 Dec 2026 12:00:10 GMT";
		await reply(await next(), {}, next25);
		const again = takeSummary();
		assert.equal(new URLSearchParams(again.name.split("?")[1]).get("to"), "2026-12-25T12:01:00.000Z");
		await reply(again, {}, next25);
		assert.equal(network.count(), 0, "한 번만 다시 읽는다");
		await reply(await next(), {}, DATE);
		await reply(takeSummary());
	});

	QUnit.test("넓은 구간이 무거워 실패하면 상단은 짧은 구간으로 읽는다", async function (assert) {
		await visit("#/overview?range=30d");
		await reply(takeSummary(), { events: down("search_timeout") });
		const header = takeSummary();
		assert.equal(spanOf(header), HOUR / 4);
		await reply(header);
		assert.true(text("#ingest-status").startsWith("정상"));
		assert.true(body("events").prop("hidden"));
	});

	QUnit.test("검색 화면에서는 상단만 갱신한다", async function (assert) {
		await visit("#/search?q=x&range=1h");
		network.take();
		await reply(await next(), { alerts: alerts({ open: 77 }) });
		assert.equal(text("#open-alerts"), "열린 Alert 77건");
		assert.equal(text("#search-status"), "검색 중…");
	});
});
