QUnit.module("search.js", function (hooks) {
	const HTML = "<img src=x onerror=alert(1)>";
	const RANGE = { from: "2026-12-24T00:00:00.000Z", to: "2026-12-24T00:02:00.000Z" };

	hooks.beforeEach(function () { localStorage.removeItem("minisiem.search"); });
	hooks.afterEach(async function (assert) {
		await visit("#/blank");
		assert.equal(network.count(), 0, "확인하지 않은 요청이 없음");
	});

	function event(i, fields) {
		return { id: "00000000-0000-4000-8000-" + String(i).padStart(12, "0"), tenant_id: "default", timestamp: "2026-12-24T00:01:00.12Z",
			ingested_at: "2026-12-24T00:01:01Z", source_type: "auth", source: "sshd", severity: 3, message: "m" + i, attributes: {}, ...fields };
	}

	function result(items, fields) {
		return {
			items: items, total: items.length, took_ms: 41, next_cursor: null,
			histogram: { interval_seconds: 60, buckets: [{ start: RANGE.from, count: 0 }, { start: "2026-12-24T00:01:00Z", count: items.length }] },
			facets: { severity: [{ value: 3, count: items.length }], source_type: [{ value: "auth", count: items.length }], action: [{ value: "", count: 1 }] },
			...fields,
		};
	}

	async function start(query) {
		await visit(MiniSIEM.format.link("search", { q: query, ...RANGE }));
		return network.take();
	}

	// "이전"과 "다음"은 결과 요약 줄과 결과 아래에 한 벌씩 있다. 아래의 것을 돌려준다. 위의 것은 topButton이다.
	function button(text) { return $("#app-root button").filter(function () { return $(this).text() === text; }).last(); }
	function topButton(text) { return $("#search-pager button").filter(function () { return $(this).text() === text; }); }
	function submit(query) {
		$("#search-q").val(query);
		$("#search-form").trigger("submit");
	}

	QUnit.test("severity 분포는 건수가 아니라 높은 순서이고, 다른 분포는 받은 순서다", async function (assert) {
		const request = await start("");
		await request.reply(200, result([event(1)], { facets: {
			severity: [{ value: 1, count: 90 }, { value: 4, count: 7 }, { value: 5, count: 2 }, { value: 3, count: 1 }],
			source_type: [{ value: "auth", count: 60 }, { value: "web", count: 40 }] } }));
		const values = function (i) { return $("#search-facets section").eq(i).find("li > :first-child").map(function () { return $(this).text(); }).get(); };
		assert.deepEqual(values(0), ["5 치명", "4 높음", "3 보통", "1 정보"]);
		assert.deepEqual(values(1), ["auth", "web"]);
		assert.deepEqual($("#search-facets section").eq(0).find(".severity").map(function () { return this.className; }).get(),
			["severity severity-5", "severity severity-4", "severity severity-3", "severity severity-1"]);
	});

	QUnit.test("불러오는 중, 성공", async function (assert) {
		const request = await start("source=sshd");
		assert.equal(request.name, "POST /api/v1/events/search");
		assert.deepEqual(request.body, { query: "source=sshd", ...RANGE, page_size: 100 });
		assert.equal($("#search-status").text(), "검색 중…");
		assert.equal($("#search-results").attr("aria-busy"), "true");

		await request.reply(200, result([event(1, { message: HTML }), event(2)], { total: 1234 }));
		assert.equal($("#search-status").text(), "이벤트 1,234건 중 1~2번째 · 41ms");
		assert.equal($("#search-results").attr("aria-busy"), undefined);
		assert.equal($("#search-table tbody tr").length, 2);
		assert.equal($("#search-table .cell-message").first().text(), HTML);
		assert.equal($("#search-table .severity").first().text(), "3 보통");
		assert.equal($("#app-root img").length, 0);
		assert.true($("#time-range").text().startsWith(MiniSIEM.format.time(RANGE.from).slice(0, 19)));
	});

	QUnit.test("결과 없음", async function (assert) {
		const none = { severity: [], source_type: [], action: [] };
		await (await start("source=x")).reply(200, result([], { facets: none }));
		assert.equal($("#search-status").text(), "이벤트 0건 · 41ms");
		assert.true($("#search-results").text().includes("조건에 맞는 이벤트가 없습니다"));
		assert.equal($("#search-table, .histogram").length, 0);
	});

	QUnit.test("오류는 0건으로 보이지 않고, 다시 시도하면 같은 요청을 보낸다", async function (assert) {
		const first = await start("source=x");
		await first.reply(503, { code: "search_timeout", message: "기간을 좁히세요." + HTML, details: {}, request_id: HTML });
		assert.equal($("#search-status").text(), "검색하지 못했습니다.");
		assert.true($("#search-error p").text() === "기간을 좁히세요." + HTML);
		assert.true($("#search-error").text().includes(HTML));
		assert.equal($("#search-results").children().length, 0);

		button("다시 시도").trigger("click");
		const second = network.take();
		assert.deepEqual(second.body, first.body);
		await second.reply(200, result([event(1)]));
		assert.equal($("#search-error").children().length, 0);
		assert.equal($("#search-table tbody tr").length, 1);
	});

	QUnit.test.each("검색식 오류의 위치는 문자 단위다", {
		중간: ["😀 host=(", 8, "("],
		끝: ["host=", 6, "\u00a0"],
	}, async function (assert, [query, position, mark]) {
		await (await start(query)).reply(400, { code: "invalid_query", message: "m", details: { position: position, reason: HTML }, request_id: "r" });
		assert.equal($("#search-error p").text(), position + "번째 글자: " + HTML);
		assert.equal($("#search-error mark").text(), mark);
		assert.equal($("#search-error pre").text().replace(/\u00a0$/, ""), query);
		assert.equal($("#search-q").attr("aria-invalid"), "true");
		assert.equal(button("다시 시도").length, 0);
	});

	QUnit.test("늦게 온 이전 응답은 새 결과를 덮지 않는다", async function (assert) {
		const first = await start("source=first");
		const second = await start("source=second");
		assert.true(first.aborted);
		await first.reply(200, result([event(1)]));
		assert.equal($("#search-status").text(), "검색 중…");
		await second.reply(200, result([event(2)]));
		await first.reply(503, {});
		assert.equal($("#search-table .cell-message").text(), "m2");
		assert.equal($("#search-error").children().length, 0);
	});

	QUnit.test("화면을 떠나면 검색과 상세 조회를 취소한다", async function (assert) {
		const searching = await start("");
		await visit("#/blank");
		assert.true(searching.aborted);
		await (await start("")).reply(200, result([event(1)]));
		$("#search-table .time").trigger("click");
		const reading = network.take();
		await visit("#/blank");
		assert.true(reading.aborted);
	});

	QUnit.test("다음 페이지는 처음의 기간과 커서를 쓰고, 이전 페이지로 돌아온다", async function (assert) {
		await (await start("")).reply(200, result([event(1)], { total: 101, next_cursor: "c1" }));
		button("다음").trigger("click");
		const next = network.take();
		assert.deepEqual(next.body, { query: "", ...RANGE, page_size: 100, cursor: "c1" });
		await next.reply(200, result([event(2)], { total: 101 }));
		assert.equal($("#search-status").text(), "이벤트 101건 중 101~101번째 · 41ms");
		assert.true(button("다음").prop("disabled"));
		assert.equal($("#search-table tbody tr").length, 1, "현재 페이지만 있다");
		button("이전").trigger("click");
		const previous = network.take();
		assert.deepEqual(previous.body, { query: "", ...RANGE, page_size: 100 });
		await previous.reply(200, result([event(1)]));
	});

	QUnit.test("사용자가 접거나 편 분포는 페이지를 넘기거나 0건을 거쳐도 그대로이고, 화면에 다시 들어오면 잊는다", async function (assert) {
		await (await start("")).reply(200, result([event(1)], { total: 101, next_cursor: "c1" }));
		const first = $("#search-facets").prop("open");
		// 스크립트로 바꾼 것은 기억하지 않는다.
		$("#search-facets").prop("open", !first);
		button("다음").trigger("click");
		await network.take().reply(200, result([event(2)], { total: 101 }));
		assert.equal($("#search-facets").prop("open"), first);

		for (const open of [!first, first]) {
			$("#search-facets > summary").trigger("click");
			assert.equal($("#search-facets").prop("open"), open, "누르면 바뀐다");
			await (await start("x" + open)).reply(200, result([]));
			assert.equal($("#search-facets").length, 0, "0건");
			await (await start("y" + open)).reply(200, result([event(3)]));
			assert.equal($("#search-facets").prop("open"), open);
		}

		$("#search-facets > summary").trigger("click");
		await visit("#/blank");
		await (await start("")).reply(200, result([event(1)]));
		assert.equal($("#search-facets").prop("open"), first);
	});

	QUnit.test("표에 키보드로 들어오면 머리글 뒤의 윗변을 꺼내고, 다른 창에서 돌아온 focus에는 움직이지 않는다", async function (assert) {
		await (await start("")).reply(200, result([event(1)]));
		const $header = $(".app-header").css({ position: "fixed", top: 0, height: "1000000px" }); // 표의 윗변보다 아래까지 덮는다.
		const table = $("#search-table")[0];
		let moved = 0;
		table.scrollIntoView = function () { moved++; };
		try {
			$("#search-q").trigger("focus");
			table.focus();
			assert.equal(moved, 1, "문서 안에서 옮겨 온 focus");
			table.dispatchEvent(new FocusEvent("focus"));
			assert.equal(moved, 1, "relatedTarget이 없는 focus");
		} finally {
			$header.removeAttr("style");
		}
	});

	QUnit.test("페이지 크기를 바꾸면 첫 페이지부터 다시 찾고, 열과 함께 기억한다", async function (assert) {
		await (await start("")).reply(200, result([event(1, { username: "kim" })], { next_cursor: "c1" }));
		$("#search-size").val("50").trigger("change");
		const resized = network.take();
		assert.deepEqual(resized.body, { query: "", ...RANGE, page_size: 50 });
		await resized.reply(200, result([event(1, { username: "kim" })]));

		assert.equal($("#search-table .cell-username").text(), "kim");
		$("#search-columns input[value=username]").prop("checked", false).trigger("change");
		$("#search-columns input[value=id]").prop("checked", true).trigger("change");
		assert.equal($("#search-table .cell-username").length, 0);
		assert.equal($("#search-table .cell-id").text(), event(1).id);

		await visit("#/blank");
		const again = await start("");
		assert.equal(again.body.page_size, 50);
		assert.false($("#search-columns input[value=username]").prop("checked"));
		assert.true($("#search-columns input[value=id]").prop("checked"));
	});

	QUnit.test.each("응답을 기다리는 동안 열을 바꾸면 응답이 온 뒤에 반영한다", {
		"목록에서 집계로": ["source=sshd", [event(1, { username: "kim" })], "| stats count by host", [{ key: "h", count: 40 }], ["h", "40"]],
		"집계에서 목록으로": ["| stats count by host", [{ key: "h", count: 40 }], "source=sshd", [event(1, { username: "kim" })], null],
	}, async function (assert, [before, old, after, items, cells]) {
		const text = function () { return $("#search-table").text(); };
		await (await start(before)).reply(200, result(old));
		const shown = text();
		const waiting = await start(after);
		$("#search-columns input[value=username]").prop("checked", false).trigger("change");
		assert.equal(text(), shown, "이전 결과를 새 검색식으로 다시 그리지 않는다");
		await waiting.reply(200, result(items));
		if (cells) assert.deepEqual($("#search-table td").map(function () { return $(this).text(); }).get(), cells);
		else assert.deepEqual([$("#search-table .cell-host").length, $("#search-table .cell-username").length], [1, 0]);
	});

	QUnit.test("다시 시도를 누르면 focus가 결과 요약으로 간다", async function (assert) {
		await (await start("")).reply(503, { code: "search_failed", message: "m", details: {}, request_id: "r" });
		button("다시 시도").trigger("focus").trigger("click");
		await network.take().reply(200, result([event(1)]));
		assert.equal(document.activeElement.id, "search-status");
	});

	QUnit.test("응답을 기다리는 동안 옮긴 focus는 가져가지 않는다", async function (assert) {
		await (await start("")).reply(200, result([event(1)], { total: 101, next_cursor: "c1" }));
		button("다음").trigger("focus").trigger("click");
		$("#search-q").trigger("focus");
		await network.take().reply(200, result([event(2)], { total: 101 }));
		assert.equal(document.activeElement.id, "search-q");

		button("이전").trigger("focus").trigger("click");
		await network.take().reply(200, result([event(1)]));
		assert.equal(document.activeElement.id, "search-status", "옮기지 않았으면 요약으로 간다");
	});

	QUnit.test("깨진 설정은 기본값으로 연다", async function (assert) {
		for (const saved of ["{", "null", '{"columns":[1,"x"],"size":7}']) {
			localStorage.setItem("minisiem.search", saved);
			assert.equal((await start("")).body.page_size, 100, saved);
			await visit("#/blank");
		}
	});

	QUnit.test("분포를 누르면 조건이 더해진다", async function (assert) {
		await (await start("source=sshd | sort host asc")).reply(200, result([event(1)]));
		const changed = hashChanged();
		$("#search-facets button").last().trigger("click"); // action의 값 없음
		await changed;
		assert.deepEqual(network.take().body, { query: 'source=sshd action="" | sort host asc', ...RANGE, page_size: 100 });
	});

	QUnit.test("집계는 그룹을 보여 주고, 그룹을 누르면 이벤트를 찾는다", async function (assert) {
		const groups = [{ key: "2001:db8::1", count: 5000 }, { key: null, count: 1 }];
		await (await start("source=sshd | stats count by src_ip")).reply(200, result(groups, { total: 5001 }));
		assert.equal($("#search-status").text(), "이벤트 5,001건 · 그룹 2개 · 41ms");
		assert.deepEqual($("#search-table td").map(function () { return $(this).text(); }).get(), ["2001:db8::1", "5,000", "(값 없음)", "1"]);
		const changed = hashChanged();
		$("#search-table button").last().trigger("click");
		await changed;
		assert.equal(network.take().body.query, 'source=sshd src_ip=""');
	});

	QUnit.test.each("서로 다른 값의 수도 건수처럼 보여 준다", {
		"그룹": ["source=sshd | stats dc(src_ip) by host | sort dc asc", [{ key: "h", dc: 1200 }, { key: "", dc: 0 }],
			["host", "서로 다른 src_ip 수"], ["h", "1,200", "(값 없음)", "0"], " · 그룹 2개"],
		"띄어 쓴 그룹": ["| STATS Dc ( attributes.a-b )by src_ip", [{ key: null, dc: 2 }], ["src_ip", "서로 다른 attributes.a-b 수"], ["(값 없음)", "2"], " · 그룹 1개"],
		"수 하나": ["| stats dc(src_ip)", [{ dc: 3 }], ["서로 다른 src_ip 수"], ["3"], ""],
		"0": ["| stats dc( src_ip )", [{ dc: 0 }], ["서로 다른 src_ip 수"], ["0"], ""],
	}, async function (assert, [query, items, head, cells, groups]) {
		await (await start(query)).reply(200, result(items, { total: 5001 }));
		assert.equal($("#search-status").text(), "이벤트 5,001건" + groups + " · 41ms");
		assert.deepEqual($("#search-table th").map(function () { return $(this).text(); }).get(), head);
		assert.deepEqual($("#search-table td").map(function () { return $(this).text(); }).get(), cells);
		assert.equal($("#search-results .note").length, 0);
		if (query.startsWith("source")) {
			const changed = hashChanged();
			$("#search-table button").first().trigger("click");
			await changed;
			assert.equal(network.take().body.query, "source=sshd host=h");
		}
	});

	QUnit.test("조건으로 만들 수 없는 그룹은 누를 수 없다", async function (assert) {
		await (await start("| stats count by attributes.x")).reply(200, result([{ key: "a".repeat(5000), count: 1 }]));
		assert.equal($("#search-table button").length, 0);
		assert.equal($("#search-table .value").text().length, 301);
	});

	QUnit.test.each("잘렸을 수 있으면 알린다", {
		"다른 필드 정렬": ["| sort host asc", { total: 2 }, true],
		"limit을 쓴 정렬": ["| sort host asc | limit 1", { total: 2 }, false],
		"모두 표시한 정렬": ["| sort host asc", {}, false],
		"다음 페이지가 있음": ["| sort timestamp asc", { total: 2, next_cursor: "c" }, false],
	}, async function (assert, [query, fields, want]) {
		await (await start(query)).reply(200, result([event(1)], fields));
		assert.equal($("#search-results .note").length === 1, want);
	});

	QUnit.test("그룹이 페이지 크기만큼 있으면 더 있을 수 있다고 알린다", async function (assert) {
		const groups = Array.from({ length: 100 }, function (_, i) { return { key: "h" + i, count: 1 }; });
		await (await start("| stats count by host")).reply(200, result(groups));
		assert.true($("#search-status").text().includes("그룹 100개 이상"));
		assert.equal($("#search-results .note").length, 1);
	});

	QUnit.test("stats count는 건수만 보여 준다", async function (assert) {
		await (await start("| stats count")).reply(200, result([{ count: 1234 }], { total: 1234 }));
		assert.equal($("#search-table td").text(), "1,234");
		assert.equal($("#search-results .note").length, 0);
	});

	QUnit.test("히스토그램은 키로 구간을 고른다", async function (assert) {
		await (await start("")).reply(200, result([event(1), event(2)])); // 1건이면 막대그래프를 그리지 않는다.
		const $bars = $(".histogram-bars");
		$bars.trigger($.Event("keydown", { key: "End" }));
		assert.true($(".histogram-readout").text().endsWith(" · 2건"));
		assert.equal($bars.attr("aria-valuenow"), "1");
		$bars.trigger($.Event("keydown", { key: "ArrowRight" }));
		assert.equal($bars.attr("aria-valuenow"), "1", "끝을 넘지 않는다");
		$bars.trigger($.Event("keydown", { key: "ArrowLeft" }));
		assert.true($(".histogram-readout").text().endsWith(" · 0건"));
		$bars.trigger($.Event("keydown", { key: "ArrowUp" }));
		assert.equal($bars.attr("aria-valuenow"), "1");
		$bars.trigger($.Event("keydown", { key: "ArrowDown" }));
		assert.equal($bars.attr("aria-valuenow"), "0");
	});

	// ---- 막대로 기간 좁히기 ----

	// 기간의 양 끝이 구간의 경계와 어긋난다. 첫 막대와 끝 막대는 30초씩만 센 것이다.
	const UNEVEN = { from: "2026-12-24T00:00:30.000Z", to: "2026-12-24T00:01:30.000Z" };
	function key(name) { $(".histogram-bars").trigger($.Event("keydown", { key: name })); }

	QUnit.test("막대그래프에 조회 범위를 넘겨, 범위에 일부만 든 막대를 부분 구간으로 알린다", async function (assert) {
		const from = "2026-12-24T00:00:30.000Z";
		await visit(MiniSIEM.format.link("search", { q: "a", from: from, to: RANGE.to }));
		await network.take().reply(200, result([event(1), event(2)])); // 1건이면 막대그래프를 그리지 않는다.
		assert.deepEqual($(".histogram-bars > div").map(function () { return this.className; }).get(), ["part", ""]);
		$(".histogram-bars").trigger("focus");
		key("Home");
		assert.equal($(".histogram-readout").text(), MiniSIEM.format.range(from, "2026-12-24T00:01:00Z") + " · 0건 · 부분 구간(1분 중 30초)");
	});
	async function pick(name) {
		const changed = hashChanged();
		$(".histogram-bars").trigger("focus");
		key(name);
		key("Enter");
		await changed;
		return network.take();
	}

	QUnit.test("막대를 고르면 검색식은 두고 그 구간만 찾으며, 양 끝의 구간은 기간 밖으로 나가지 않고, 이전 기간으로 돌아온다", async function (assert) {
		await visit(MiniSIEM.format.link("search", { q: "source=sshd", ...UNEVEN }));
		await network.take().reply(200, result([event(1), event(2)]));
		assert.true($(".histogram-readout").text().endsWith("막대를 누르거나 Enter로 그 구간만 보기"));
		assert.equal($(".picked").length, 0, "고르기 전에는 돌아갈 곳이 없다");

		const last = await pick("End");
		assert.deepEqual(last.body, { query: "source=sshd", from: "2026-12-24T00:01:00.000Z", to: UNEVEN.to, page_size: 100 }, "끝 막대는 기간의 끝에서 자른다");
		assert.equal($("#search-range").val(), "custom");
		await last.reply(200, result([event(1), event(2)], { histogram: { interval_seconds: 1, buckets: [{ start: "2026-12-24T00:01:00Z", count: 2 }, { start: "2026-12-24T00:01:01Z", count: 0 }] } }));
		assert.equal(document.activeElement.id, "search-status", "focus는 결과 요약으로 간다");
		assert.equal($(".picked").text(), "막대에서 고른 구간입니다. 이전 기간으로");
		assert.equal($(".histogram-readout").text(), "구간 1초 · 최대 2건(" + MiniSIEM.format.range("2026-12-24T00:01:00Z").slice(5) + ") · 가장 짧은 구간이라 더 좁힐 수 없습니다");
		assert.false($(".histogram-bars").hasClass("pickable"));
		key("Home");
		key("Enter"); // 1초 구간은 고를 수 없다. 요청이 나가면 afterEach가 잡는다.

		// 마우스로 누르면 focus가 버튼에 없다. 꺼진 버튼은 focus를 잃는다.
		document.activeElement.blur();
		let changed = hashChanged();
		button("이전 기간으로").trigger("click");
		assert.true(button("이전 기간으로").prop("disabled"), "두 번 눌러 두 번 돌아가지 않는다");
		await changed;
		const back = network.take();
		assert.deepEqual(back.body, { query: "source=sshd", ...UNEVEN, page_size: 100 }, "좁히기 전의 검색이다");
		await back.reply(200, result([event(1), event(2)]));
		assert.equal($(".picked").length, 0);
		assert.equal(document.activeElement.id, "search-status", "돌아온 뒤의 focus는 결과 요약이다");

		// 같은 막대를 연달아 눌러도 한 번만 좁힌다. history 항목이 둘이면 "이전 기간으로"가 같은 구간으로 간다.
		changed = hashChanged();
		$(".histogram-bars").trigger("focus");
		key("End");
		key("Enter");
		key("Enter");
		await changed;
		await network.take().reply(200, result([event(1), event(2)]));
		changed = hashChanged();
		button("이전 기간으로").trigger("click");
		await changed;
		const again = network.take();
		assert.equal(again.body.from, UNEVEN.from, "한 번에 좁히기 전으로 돌아온다");
		await again.reply(200, result([event(1), event(2)]));

		const first = await pick("Home");
		assert.deepEqual(first.body, { query: "source=sshd", from: UNEVEN.from, to: "2026-12-24T00:01:00.000Z", page_size: 100 }, "첫 막대는 기간의 시작에서 자른다");
		const narrowed = location.hash;
		await first.reply(200, result([]));
		assert.equal($(".picked").text(), "막대에서 고른 구간입니다. 이전 기간으로", "0건이어도 돌아갈 수 있다");

		// 같은 주소를 직접 열면 돌아갈 곳을 모른다. history의 표시는 막대에서 만든 항목에만 있다.
		await visit("#/blank");
		await visit(narrowed);
		await network.take().reply(200, result([event(1), event(2)]));
		assert.equal($(".picked").length, 0);
		assert.equal($(".histogram").length, 1);
	});

	QUnit.test("결과가 1건 이하이거나 구간이 하나면 막대그래프를 그리지 않고, 좁혀서 그렇게 됐으면 이유를 적는다", async function (assert) {
		const one = { histogram: { interval_seconds: 1, buckets: [{ start: RANGE.from, count: 2 }] } };
		await (await start("")).reply(200, result([event(1)]));
		assert.equal($(".histogram, .picked").length, 0, "1건");
		await (await start("x")).reply(200, result([event(1), event(2)], one));
		assert.equal($(".histogram, .picked").length, 0, "구간 하나");
		assert.equal($("#search-table tbody tr").length, 2, "결과는 그대로 있다");

		await (await start("")).reply(200, result([event(1), event(2)]));
		await (await pick("End")).reply(200, result([event(1), event(2)], one));
		assert.equal($(".histogram").length, 0);
		assert.equal($(".picked").text(), "막대에서 고른 구간입니다. 구간이 하나뿐이라 막대그래프는 숨겼습니다. 이전 기간으로");
		const changed = hashChanged();
		button("이전 기간으로").trigger("click");
		await changed;
		await network.take().reply(200, result([event(1), event(2)]));
		await (await pick("End")).reply(200, result([event(1)]));
		assert.equal($(".picked").text(), "막대에서 고른 구간입니다. 결과가 1건뿐이라 막대그래프는 숨겼습니다. 이전 기간으로");
	});

	QUnit.test("결과 요약 줄에서도 페이지를 넘기고, 누른 버튼에 focus가 남으며, 한 페이지뿐이면 없다", async function (assert) {
		await (await start("")).reply(200, result([event(1)]));
		assert.equal($("#search-pager").children().length, 0, "한 페이지");
		await (await start("x")).reply(200, result([event(1)], { total: 201, next_cursor: "c1" }));
		assert.true(topButton("이전").prop("disabled"));
		assert.equal($("#search-pager").text(), "이전1페이지다음");
		topButton("다음").trigger("focus").trigger("click");
		const second = network.take();
		assert.equal(second.body.cursor, "c1");
		assert.true($("#search-pager").prop("inert"), "기다리는 동안 다시 누를 수 없다");
		await second.reply(200, result([event(2)], { total: 201, next_cursor: "c2" }));
		assert.strictEqual(document.activeElement, topButton("다음")[0], "넘긴 버튼에 그대로 있다");
		assert.false($("#search-pager").prop("inert"));
		assert.equal($("#search-pager span").text(), "2페이지");
		topButton("다음").trigger("click");
		await network.take().reply(200, result([event(3)], { total: 201 }));
		assert.true(topButton("다음").prop("disabled"));
		assert.equal(document.activeElement.id, "search-status", "누른 버튼이 꺼지면 결과 요약으로 간다");
		topButton("이전").trigger("focus").trigger("click");
		const failed = network.take();
		assert.equal(failed.body.cursor, "c1");
		await failed.reply(500, { code: "internal", message: "실패", details: {}, request_id: "r" });
		assert.equal($("#search-pager").children().length, 0, "결과가 없으면 넘길 것도 없다");
		assert.equal(document.activeElement.id, "search-status");
	});

	QUnit.test("위에서 넘기고 기다리는 동안 옮긴 focus는 가져가지 않고, 새 검색이면 위쪽 버튼으로 돌아가지 않는다", async function (assert) {
		await (await start("x")).reply(200, result([event(1)], { total: 301, next_cursor: "c1" }));
		topButton("다음").trigger("focus").trigger("click");
		$("#search-q").trigger("focus");
		await network.take().reply(200, result([event(2)], { total: 301, next_cursor: "c2" }));
		assert.equal(document.activeElement.id, "search-q", "입력하던 곳에 그대로 있다");

		// 오류가 나도 같다.
		topButton("다음").trigger("focus").trigger("click");
		$("#search-q").trigger("focus");
		await network.take().reply(500, { code: "internal", message: "실패", details: {}, request_id: "r" });
		assert.equal(document.activeElement.id, "search-q");

		// 위쪽 버튼에 focus가 있을 때 주소가 바뀌어 다른 검색이 열리면 결과 요약으로 간다.
		await (await start("y")).reply(200, result([event(1)], { total: 301, next_cursor: "c1" }));
		topButton("다음").trigger("focus");
		const other = await start("z");
		await other.reply(200, result([event(1)], { total: 301, next_cursor: "c1" }));
		assert.equal(document.activeElement.id, "search-status");

		// 아래에서 넘긴 뒤에 위쪽 버튼으로 가지 않는다.
		topButton("다음").trigger("focus").trigger("click");
		await network.take().reply(200, result([event(2)], { total: 301, next_cursor: "c2" }));
		assert.strictEqual(document.activeElement, topButton("다음")[0]);
		button("다음").trigger("focus").trigger("click");
		await network.take().reply(200, result([event(3)], { total: 401, next_cursor: "c3" }));
		assert.false(topButton("다음").prop("disabled"));
		assert.equal(document.activeElement.id, "search-status");
	});

	QUnit.test("두 번 누른 둘째 누름은 새로 그린 같은 자리의 버튼과 막대를 움직이지 않는다", async function (assert) {
		// 응답이 빠르면 둘째 누름 전에 화면이 새로 그려진다. 브라우저는 둘째 click의 detail을 2로 준다.
		const second = function () { return $.Event("click", { detail: 2 }); };
		const wait = function (ms) { return new Promise(function (resolve) { setTimeout(resolve, ms); }); };
		const pages = { total: 301, next_cursor: "c1" };
		await (await start("source=sshd")).reply(200, result([event(1), event(2)], pages));
		topButton("다음").trigger(second());
		button("다음").trigger(second());
		assert.equal(network.count(), 0, "페이지를 넘기지 않는다");

		// 마우스로 막대를 두 번 누른 둘째도 같다.
		const press = function (type, detail) {
			$(".histogram-bars > div")[1].dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: type }));
			$(".histogram-bars > div")[1].dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
			$(".histogram-bars > div")[1].dispatchEvent(new PointerEvent("click", { bubbles: true, pointerType: type, detail: detail }));
		};
		const here = location.hash;
		press("mouse", 2);
		await wait(20);
		assert.equal(location.hash, here);

		// 터치는 첫 누름이 건수 보기, 둘째가 이동이다. 빠르게 두 번 두드려도 넘어가고, 새로 그린 막대의 첫 누름은 다시 건수 보기다.
		$(".histogram-bars").trigger("mouseleave"); // 마우스가 가리켜 둔 막대를 푼다.
		press("touch", 1);
		await wait(20);
		assert.equal(location.hash, here);
		let moved = hashChanged();
		press("touch", 2);
		await moved;
		const narrowed = location.hash;
		await network.take().reply(200, result([event(1), event(2)], pages));
		press("touch", 3);
		await wait(20);
		assert.equal(location.hash, narrowed, "셋째 누름은 새 막대의 첫 누름이다");

		// "이전 기간으로"의 둘째 누름은 돌아가지 않는다. 첫 누름과 키보드는 돌아간다.
		button("이전 기간으로").trigger(second());
		await wait(20);
		assert.deepEqual([location.hash, button("이전 기간으로").prop("disabled")], [narrowed, false]);
		moved = hashChanged();
		button("이전 기간으로").trigger($.Event("click", { detail: 0 }));
		await moved;
		assert.equal(location.hash, here);
		await network.take().reply(200, result([event(1), event(2)], pages));

		// 마우스의 첫 누름과 키보드의 click은 넘긴다.
		topButton("다음").trigger($.Event("click", { detail: 1 }));
		await network.take().reply(200, result([event(3)], { total: 301, next_cursor: "c2" }));
		topButton("다음").trigger($.Event("click", { detail: 0 }));
		assert.equal(network.take().body.cursor, "c2");
		await visit("#/blank");
	});

	// ---- 적용하지 않은 조건 ----

	// 날짜 입력은 0초를 빼고 돌려준다.
	const PERIOD = " · 기간 " + MiniSIEM.format.time(RANGE.from).slice(0, 16) + " ~ " + MiniSIEM.format.time(RANGE.to).slice(0, 16);
	function type(id, value, event) { $("#" + id).val(value).trigger(event || "input"); }
	function changed() { return $("#search-form label.changed").map(function () { return $(this).children(":last").attr("id"); }).get(); }

	QUnit.test("폼이 화면의 결과를 만든 조건과 다르면 세 곳에 알리고, 되돌리거나 다시 검색하면 지운다", async function (assert) {
		await (await start(HTML)).reply(200, result([event(1)]));
		const $live = $("#search-form [role=status]"), $stale = $(".search-bar .stale");
		const before = "바꾸기 전: " + HTML + PERIOD;
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [[], true, ""]);
		assert.equal($("#search-form .unapplied").length, 0, "버튼 옆에는 두지 않는다");

		type("search-q", " " + HTML + "\n");
		assert.deepEqual(changed(), [], "앞뒤 공백만 다르면 바뀐 것이 아니다");
		type("search-q", "b");
		assert.deepEqual(changed(), ["search-q"]);
		assert.equal($("#search-form label.changed").text().replace(/\s+/g, " ").trim(), "검색식 · 바뀜");
		assert.deepEqual([$stale.prop("hidden"), $stale.text(), $stale.attr("title")], [false, "바꾸기 전 조건의 결과", before]);
		assert.equal($stale.prev()[0].id, "search-status", "결과 요약의 바로 뒤다");
		assert.equal($live.text(), "바꾼 조건을 아직 적용하지 않았습니다.");
		// 낭독 글은 같음에서 다름으로 넘어갈 때만 넣는다. 글자를 칠 때마다 다시 넣으면 그때마다 읽힌다.
		$live.text("한 번만");
		type("search-q", "bb");
		assert.equal($live.text(), "한 번만");
		$live.text("바꾼 조건을 아직 적용하지 않았습니다.");
		type("search-range", "24h", "change");
		assert.deepEqual(changed(), ["search-q", "search-range"]);
		assert.equal($("#search-form .changed-mark").length, 2, "표시는 하나씩이다");
		// 시작과 끝은 직접 지정일 때만 조건이다. 가려진 입력란의 값은 비교하지 않는다.
		type("search-from", "2026-12-24T09:00:01");
		assert.deepEqual(changed(), ["search-q", "search-range"]);
		type("search-from", MiniSIEM.format.time(RANGE.from).replace(" ", "T"));
		type("search-q", HTML);
		type("search-range", "custom", "change");
		type("search-to", "2026-12-24T09:02:01");
		assert.deepEqual(changed(), ["search-to"]);
		type("search-to", MiniSIEM.format.time(RANGE.to).replace(" ", "T"));
		assert.deepEqual([changed(), $stale.prop("hidden"), $stale.attr("title"), $live.text()], [[], true, undefined, ""], "되돌리면 모두 사라진다");

		// 고친 조건으로 검색하는 동안에는 그대로다. 화면에 있는 것은 아직 앞의 결과다. 응답이 오면 새 결과와 비교한다.
		type("search-q", "b");
		const moved = hashChanged();
		$("#search-form").trigger("submit");
		await moved;
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [["search-q"], false, "바꾼 조건을 아직 적용하지 않았습니다."]);
		assert.equal($stale.attr("title"), before);
		type("search-q", "c");
		const request = network.take();
		await request.reply(200, result([event(1)]));
		assert.deepEqual(changed(), ["search-q"]);
		assert.equal($stale.attr("title"), "바꾸기 전: b" + PERIOD);

		// 검색하지 못하면 앞의 결과가 화면에 없으므로 비교하지 않는다.
		const again = hashChanged();
		$("#search-form").trigger("submit");
		await again;
		await network.take().reply(500, { code: "internal", message: "실패", details: {}, request_id: "r" });
		type("search-q", "d");
		assert.deepEqual([changed(), $stale.prop("hidden"), $live.text()], [[], true, ""]);
	});

	QUnit.test("고친 채 주소로 다른 검색이 열리면 기다리는 동안에도 표시가 없다", async function (assert) {
		await (await start("a")).reply(200, result([event(1)]));
		type("search-q", "b");
		assert.deepEqual(changed(), ["search-q"]);
		const request = await start("c"); // 뒤로 가기나 값 누르기처럼 폼을 거치지 않았다.
		assert.deepEqual([changed(), $(".search-bar .stale").prop("hidden"), $("#search-form [role=status]").text()], [[], true, ""]);
		await request.reply(200, result([event(1)]));
		assert.deepEqual(changed(), []);
	});

	QUnit.test("검색식 없이 찾은 결과는 조건 없음이라고 적고, 페이지 크기는 비교하지 않는다", async function (assert) {
		await (await start("a")).reply(200, result([event(1)]));
		// 표시가 없을 때 주소가 바뀌면(뒤로 가기, 다른 화면에서 옴) 기다리는 동안에도 표시가 없다.
		const request = await start("");
		assert.deepEqual([changed(), $("#search-form [role=status]").text()], [[], ""]);
		await request.reply(200, result([event(1)]));
		type("search-q", "a");
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: 조건 없음" + PERIOD);
		// 상대 기간은 고른 이름으로 적는다.
		await visit("#/search?range=24h");
		await network.take().reply(200, result([event(1)]));
		type("search-range", "7d", "change");
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: 조건 없음 · 기간 최근 24시간");
		type("search-range", "24h", "change");
		await (await start("")).reply(200, result([event(1)]));
		type("search-q", "a");
		$("#search-size").val("50").trigger("change");
		await network.take().reply(200, result([event(1)]));
		assert.deepEqual(changed(), ["search-q"], "같은 검색의 다른 페이지 크기다");
	});

	// ---- 세션이 끝났을 때 ----

	const EXPIRED = { code: "unauthenticated", message: "로그인이 필요합니다.", details: null, request_id: "r" };
	async function relogin() {
		$("#login-password").val("right");
		$("#login-form").trigger("submit");
		const login = network.take();
		if (login.name !== "POST /api/v1/login") throw new Error("로그인이 아님: " + login.name);
		await login.reply(200, { username: $("#login-username").val() });
	}
	// 다시 들어온 화면이 보낸 검색을 돌려주고, 상단이 읽는 것은 실패로 답한다.
	async function takeSearch() {
		let found;
		while (network.count()) {
			const request = network.take();
			if (request.name === "POST /api/v1/events/search") found = request;
			else await request.reply(503, {});
		}
		return found;
	}

	QUnit.test("세션이 끝난 뒤 같은 사용자가 다시 로그인하면 적용하지 않은 검색식과 기간이 남고, 끊긴 검색은 주소의 조건으로 이어진다", async function (assert) {
		const request = await start("a");
		type("search-q", "쓰던 검색식");
		type("search-range", "24h", "change");
		await request.reply(401, EXPIRED); // 요약이 30초마다 401을 받을 수 있어, 아무것도 누르지 않아도 생긴다.
		assert.true($("#login-dialog")[0].open);
		await relogin();
		const again = await takeSearch();
		assert.deepEqual(again.body, { query: "a", ...RANGE, page_size: 100 }, "끊긴 검색은 주소의 조건이다");
		assert.deepEqual([$("#search-q").val(), $("#search-range").val()], ["쓰던 검색식", "24h"]);
		assert.false($(".search-custom").is(":visible"), "기간에 맞게 직접 지정의 입력란을 감춘다");
		await again.reply(200, result([event(1)]));
		assert.deepEqual(changed(), ["search-q", "search-range"], "결과가 오면 적용하지 않은 조건으로 표시한다");
		assert.equal($(".search-bar .stale").attr("title"), "바꾸기 전: a" + PERIOD);

		// 넣어 둔 값으로 검색하면 그 값이 나간다.
		const moved = hashChanged();
		$("#search-form").trigger("submit");
		await moved;
		const typed = network.take();
		assert.equal(typed.body.query, "쓰던 검색식");
		assert.equal(new Date(typed.body.to) - new Date(typed.body.from), 24 * 3600 * 1000);
		await typed.reply(200, result([event(1)]));
		assert.deepEqual(changed(), []);
	});

	QUnit.test("상대 기간에서 감춰진 시작과 끝은 다시 로그인한 때의 구간이고, 직접 지정으로 바꿔 둔 것은 그때 보이던 값이 남는다", async function (assert) {
		const now = Date.now, HOURS = 3600 * 1000;
		const body = async function (range) { // 지금 폼의 기간으로 검색해 나간 구간을 본다.
			const moved = hashChanged();
			$("#search-form").trigger("submit");
			await moved;
			const request = network.take();
			await request.reply(200, result([event(1)]));
			return [request.body.from, request.body.to];
		};
		try {
			// 폼을 고치지 않고 만료됐다. 10시간 뒤에 로그인한다.
			await visit("#/search?q=a&range=1h");
			const first = network.take();
			await first.reply(401, EXPIRED);
			Date.now = function () { return now() + 10 * HOURS; };
			await relogin();
			const second = await takeSearch();
			assert.true(new Date(second.body.to) - new Date(first.body.to) >= 10 * HOURS - 2000, "끊긴 검색은 지금을 기준으로 다시 잡는다");
			await second.reply(200, result([event(1)]));
			assert.deepEqual(changed(), []);
			type("search-range", "custom", "change");
			assert.deepEqual(changed(), ["search-range"], "보이는 시작과 끝은 방금 조회한 구간이라 바뀐 것이 아니다");
			assert.deepEqual(await body(), [second.body.from, second.body.to], "10시간 전의 구간이 나가지 않는다");

			// 상대 기간에서 직접 지정으로 바꿔 두고 만료됐다. 그때 보이던 시작과 끝이 남는다.
			await visit("#/search?q=b&range=1h");
			const third = network.take();
			await third.reply(200, result([event(1)]));
			type("search-range", "custom", "change");
			const shownFrom = $("#search-from").val();
			MiniSIEM.api.request("GET", "/x").catch(function () {});
			await network.take().reply(401, EXPIRED);
			Date.now = function () { return now() + 20 * HOURS; };
			await relogin();
			await (await takeSearch()).reply(200, result([event(1)]));
			assert.deepEqual([$("#search-range").val(), $("#search-from").val()], ["custom", shownFrom]);
			assert.true($(".search-custom").is(":visible"));
			const [from] = await body();
			assert.true(Math.abs(new Date(from) - new Date(third.body.from)) < 1000, "넣어 둔 구간으로 검색한다"); // 입력란은 밀리초를 버릴 수 있다.
		} finally {
			Date.now = now;
		}
	});

	QUnit.test("다시 로그인하기 전에 주소가 바뀌었거나 값을 누른 직후에 끝났으면 폼은 주소의 값이다", async function (assert) {
		// 분포의 값을 누른 직후에 세션이 끝났다. 폼은 누른 값이 든 새 주소의 것이고 다시 로그인해도 그대로다.
		await (await start("a")).reply(200, result([event(1)]));
		type("search-q", "버릴 글");
		const moved = hashChanged();
		$("#search-facets section").eq(1).find("button").first().trigger("click");
		await moved;
		const pressed = network.take();
		assert.equal(pressed.body.query, "a source_type=auth");
		await pressed.reply(401, EXPIRED);
		await relogin();
		const again = await takeSearch();
		assert.equal(again.body.query, "a source_type=auth");
		assert.equal($("#search-q").val(), "a source_type=auth");
		await again.reply(200, result([event(1)]));
		assert.deepEqual(changed(), []);

		// 로그인을 받는 동안 뒤로 가서 주소가 바뀌었다. 넣어 둔 값이 아니라 그 주소의 값이다.
		type("search-q", "쓰던 검색식");
		MiniSIEM.api.request("GET", "/x").catch(function () {});
		await network.take().reply(401, EXPIRED);
		const back = hashChanged();
		history.back();
		await back;
		assert.equal(network.count(), 0, "묻는 동안에는 화면이 따르지 않는다");
		await relogin();
		const other = await takeSearch();
		assert.equal(other.body.query, "a");
		assert.equal($("#search-q").val(), "a");
		await other.reply(200, result([event(1)]));
		assert.deepEqual(changed(), []);
	});

	QUnit.test("상세는 누가, 어디, 결과와 message를 맨 위에 모으고, 그 값만 복사할 수 있다", async function (assert) {
		const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
		const copied = [];
		let fail = false;
		Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: function (text) { copied.push(text); return fail ? Promise.reject(new Error("x")) : Promise.resolve(); } } });
		const names = function (selector) { return $("#event-body").find(selector).map(function () { return $(this).text(); }).get(); };
		const wait = function (ms) { return new Promise(function (resolve) { setTimeout(resolve, ms); }); };
		// "복사함"을 되돌리는 1.5초 타이머만 시험이 쥔다. 실제 시간을 기다리면 느린 CI에서 시험이 끝난 뒤에 확인이 돈다.
		const { setTimeout: realSet, clearTimeout: realClear } = window;
		const backs = new Map();
		let last = 1e9;
		window.setTimeout = function (run, ms) { return ms === 1500 ? (backs.set(++last, run), last) : realSet(run, ms); };
		window.clearTimeout = function (id) { if (!backs.delete(id)) realClear(id); };
		try {
			const long = "가".repeat(400);
			const full = event(1, { src_ip: "10.0.0.8", username: HTML, host: "web-01", dst_ip: "10.0.0.9", action: "failure", category: "authentication",
				process_name: "sshd", event_code: "4625", tags: ["a"], message: long, ingested_at: "2026-12-24T00:01:01.92Z", raw: {} });
			await (await start("source=sshd")).reply(200, result([full]));
			$("#search-table tbody tr").trigger("click");
			await network.take().reply(200, JSON.stringify(full));
			assert.deepEqual(names("> .event-head > *"), ["3 보통", MiniSIEM.format.time(full.timestamp), "수집 1.8초 뒤"]);
			assert.deepEqual(names("dl.event-key dt"), ["src_ip", "username", "host", "dst_ip", "action", "category"]);
			assert.deepEqual($("dl.event-key .group-start").map(function () { return $(this).text(); }).get().filter(function (text, i) { return i % 2 === 0; }), ["host", "action"], "묶음 사이를 띄운다");
			assert.deepEqual(names("dl:not(.event-key, .event-attributes) dt"), ["source_type", "source", "process_name", "event_code", "tags", "id", "tenant_id", "timestamp", "ingested_at"]);
			assert.deepEqual($("#event-body").children("dl, .event-message, ul, pre").map(function () { return this.className || this.tagName; }).get(),
				["event-key", "event-message", "event-related", "DL", "PRE"], "값, message, 새 검색, 나머지, 원본의 순서");
			assert.equal($("#event-body > dl")[0].className, "event-key", "폭이 바뀔 때 자리를 지키는 기준이 맨 위의 값이다");

			// 남는 열의 안내. host는 1366px부터 보이는 조각이다(CSS). 상세를 연 채 열을 켜고 꺼도 바로 따른다.
			const note = function () { return [$("#search-narrow-note").text(), $("#search-narrow-note .from-1366").text()]; };
			const NOTE = function (kept) { return "상세를 연 동안에는 표에 시각, 심각도" + kept + ", message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다."; };
			const pick = function (name) { $("#search-columns input").filter(function () { return this.value === name; }).trigger("click"); };
			assert.deepEqual(note(), [NOTE(", src_ip, host"), ", host"]);
			pick("src_ip");
			assert.deepEqual(note(), [NOTE(", host"), ", host"]);
			pick("host");
			assert.deepEqual(note(), [NOTE(""), ""]);
			pick("src_ip");
			assert.deepEqual(note(), [NOTE(", src_ip"), ""]);
			pick("host");
			assert.deepEqual(note(), [NOTE(", src_ip, host"), ", host"]);

			// 복사는 여섯 값과 message에만 있고, 줄임표 없이 전체를 넣는다. 검색은 바꾸지 않는다.
			assert.deepEqual($("#event-body .copy").map(function () { return this.getAttribute("aria-label"); }).get(),
				["src_ip 값 복사", "username 값 복사", "host 값 복사", "dst_ip 값 복사", "action 값 복사", "category 값 복사", "message 복사"]);
			assert.equal($("dl:not(.event-key) .copy").length, 0);
			$("#event-body .copy").eq(1).trigger("click");
			$("#event-body .copy").last().trigger("click");
			await wait(0);
			assert.deepEqual(copied, [HTML, long]);
			assert.deepEqual([$("#event-body .copy").eq(1).text(), $("#event-body [role=status]").text()], ["복사함", "message 복사함"]);
			assert.equal(network.count(), 0);
			assert.equal($("#search-q").val(), "source=sshd");
			// 1.5초 안에 다시 누르면 그때부터 다시 1.5초다. 앞의 타이머는 지워져 일찍 되돌리지 못한다.
			const [first] = backs.keys();
			$("#event-body .copy").eq(1).trigger("click");
			await wait(0);
			assert.deepEqual([backs.has(first), backs.size], [false, 2], "앞의 타이머를 지우고 새로 건다. 다른 버튼의 것은 그대로다");
			assert.equal($("#event-body .copy").eq(1).text(), "복사함", "앞의 타이머가 일찍 되돌리지 않는다");
			for (const run of [...backs.values()]) run();
			backs.clear();
			assert.deepEqual([$("#event-body .copy").eq(1).text(), $("#event-body [role=status]").text()], ["복사", ""], "글을 되돌릴 때 알림도 비운다");
			copied.length = 0;
			fail = true;
			$("#event-body .copy").first().trigger("click");
			await wait(0);
			assert.deepEqual([$("#event-body .copy").first().text(), $("#event-body [role=status]").text()], ["복사하지 못함", "src_ip 값 복사하지 못함"]);
			assert.true(names(".note")[0].includes("복사는 값만 클립보드에 넣고"));

			// 값을 누르면 지금처럼 조건에 더한다.
			const moved = hashChanged();
			$("dl.event-key button.value").first().trigger("click");
			await moved;
			assert.equal(network.take().body.query, "source=sshd src_ip=10.0.0.8");

			// 값이 거의 없는 이벤트는 빈 줄 없이 줄어든다. 이벤트 시각이 수집보다 늦을 수 있다.
			const bare = event(2, { host: "web-01", timestamp: "2026-12-24T00:05:00Z", ingested_at: "2026-12-24T00:01:00Z", raw: {} });
			await (await start("source=sshd")).reply(200, result([bare]));
			$("#search-table tbody tr").trigger("click");
			await network.take().reply(200, JSON.stringify(bare));
			assert.deepEqual(names("dl.event-key dt"), ["host"]);
			assert.equal($("dl.event-key .group-start").length, 0);
			assert.equal(names("> .event-head small")[0], "수집보다 4분 늦은 시각");
			// 59.96초는 "60초"가 아니라 "1분"이다.
			const edge = event(3, { timestamp: "2026-12-24T00:01:00Z", ingested_at: "2026-12-24T00:01:59.96Z", raw: {} });
			$("#event-close").trigger("click");
			await (await start("source=sshd severity=3")).reply(200, result([edge])); // 주소가 같으면 다시 검색하지 않는다.
			$("#search-table tbody tr").trigger("click");
			await network.take().reply(200, JSON.stringify(edge));
			assert.equal(names("> .event-head small")[0], "수집 1분 뒤");

			// 클립보드를 쓸 수 없는 주소에서는 버튼을 그리지 않는다.
			Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
			$("#event-close").trigger("click");
			$("#search-table tbody tr").trigger("click");
			await network.take().reply(200, JSON.stringify(bare));
			assert.equal($("#event-body .copy").length, 0);
			assert.equal(names(".note")[0], "밑줄 친 값을 누르면 지금 검색에 조건으로 더합니다.");
		} finally {
			if (clipboard) Object.defineProperty(navigator, "clipboard", clipboard); else delete navigator.clipboard;
			Object.assign(window, { setTimeout: realSet, clearTimeout: realClear });
			$("#event-close").trigger("click");
		}
	});

	QUnit.test("상세는 시각을 함께 넘기고, 원문의 수를 그대로 보여 준다", async function (assert) {
		await (await start("source=sshd")).reply(200, result([event(1)]));
		const opener = $("#search-table .time")[0];
		$("#search-table tbody tr").trigger("click");
		const $drawer = $("#event-drawer");
		assert.true($drawer[0].open);
		assert.true($drawer.text().includes("불러오는 중"));
		const request = network.take();
		assert.equal(request.name, "GET /api/v1/events/" + event(1).id + "?timestamp=2026-12-24T00%3A01%3A00.12Z");

		const text = JSON.stringify(event(1, { username: HTML, tags: ["a", "b c"], attributes: "ATTRIBUTES", raw: "RAW" }))
			.replace('"ATTRIBUTES"', '{"n":18446744073709551615,"n.x":1,"o":{"ok":true},"none":"","null":"null","l":[1]}')
			.replace('"RAW"', '{"n":9007199254740993,"n":1.0}');
		await request.reply(200, text);
		assert.equal($drawer.find("pre").text(), '{\n  "n": 9007199254740993,\n  "n": 1.0\n}');
		const values = {};
		$drawer.find("dl.event-attributes dt").each(function () { values[$(this).text()] = [$(this).next().text(), $(this).next().find("button").length]; });
		assert.deepEqual(values, {
			"attributes.n": ["18446744073709551615", 1], "attributes.n.x": ["1", 1], "attributes.o.ok": ["true", 1],
			"attributes.none": ["", 0], "attributes.null": ["null", 1], "attributes.l": ["[1]", 0],
		});
		assert.equal($drawer.find("img").length, 0);
		// 새 검색: 조건 없는 앞뒤 5분이 먼저고, 값마다 앞뒤 30분이다.
		assert.deepEqual($drawer.find("ul li").map(function () { return $(this).text(); }).get(),
			["앞뒤 5분의 모든 이벤트 · 조건 없음", 'username="' + HTML + '" · 앞뒤 30분']);
		assert.deepEqual($drawer.find("ul a").map(function () { return Object.fromEntries(new URLSearchParams(this.getAttribute("href").split("?")[1])); }).get(), [
			{ q: "", from: "2026-12-23T23:56:00.120Z", to: "2026-12-24T00:06:00.120Z" },
			{ q: 'username="' + HTML + '"', from: "2026-12-23T23:31:00.120Z", to: "2026-12-24T00:31:00.120Z" }]);

		$("#event-close").trigger("click");
		assert.false($drawer[0].open);
		assert.equal(document.activeElement, opener);
	});

	QUnit.test("상세 오류는 상세 안에 보이고 검색 결과는 남는다", async function (assert) {
		await (await start("")).reply(200, result([event(1)]));
		$("#search-table .time").trigger("click");
		await network.take().reply(404, { code: "event_not_found", message: "찾지 못했습니다.", details: {}, request_id: "r" });
		assert.true($("#event-drawer [role=alert]").text().includes("찾지 못했습니다."));
		assert.equal($("#search-table tbody tr").length, 1);
		button("다시 시도").trigger("focus").trigger("click");
		assert.true(network.take().name.startsWith("GET /api/v1/events/"));
		assert.equal(document.activeElement.id, "event-close", "focus가 상세 안에 남는다");
	});

	QUnit.test("Enter로 검색하고, 한글 조합 중의 Enter와 Shift+Enter는 넘긴다", async function (assert) {
		await (await start("")).reply(200, result([event(1)]));
		const press = function (init) {
			$("#search-q")[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...init }));
		};
		$("#search-q").val("로그인");
		press({ isComposing: true });
		press({ shiftKey: true });
		assert.equal(network.count(), 0);
		const changed = hashChanged();
		press({});
		await changed;
		assert.equal(network.take().body.query, "로그인");
	});

	QUnit.test("고치지 않은 검색식과 기간은 다시 검색해도 그대로다", async function (assert) {
		// textarea는 \r을 버리고, 날짜 입력은 시간대와 밀리초 아래를 버린다.
		await visit(MiniSIEM.format.link("search", { q: 'host="a\r\nb"', from: "2026-12-24T09:00:00.0005+09:00", to: RANGE.to }));
		const first = network.take();
		await first.reply(200, result([event(1)]));
		$("#search-form").trigger("submit");
		assert.deepEqual(network.take().body, first.body);
	});

	QUnit.test("기간", async function (assert) {
		await visit("#/search?range=24h");
		const relative = network.take().body;
		assert.equal(new Date(relative.to) - new Date(relative.from), 24 * 3600 * 1000);
		assert.true(new Date(relative.to) >= Date.now() - 1000);
		await visit("#/search?range=toString");
		const unknown = network.take().body;
		assert.equal(new Date(unknown.to) - new Date(unknown.from), 3600 * 1000);

		$("#search-range").val("custom").trigger("change");
		$("#search-from").val("");
		submit("x");
		assert.true($("#search-error").text().includes("시작과 끝"));
		assert.equal(document.activeElement.id, "search-from");
		$("#search-from").val("275000-01-01T00:00");
		submit("x");
		assert.true($("#search-error").text().includes("기간을 읽을 수 없음"));
		assert.equal(document.activeElement.id, "search-from");
		$("#search-from").val("2026-12-24T09:00:00");
		$("#search-to").val("2026-12-24T10:00:00");
		const changed = hashChanged();
		submit("x");
		await changed;
		assert.deepEqual(network.take().body, { query: "x", page_size: 100,
			from: new Date(2026, 11, 24, 9).toISOString(), to: new Date(2026, 11, 24, 10).toISOString() });

		// 주소를 잘못 고쳐도 화면은 멈추지 않고 서버의 오류를 보여 준다.
		await visit("#/search?from=x&to=" + encodeURIComponent(HTML));
		await network.take().reply(400, { code: "invalid_time", message: "시각 오류", details: { field: "from" }, request_id: "r" });
		assert.true($("#search-error").text().includes("시각 오류"));
		assert.true($("#time-range").text().includes(HTML));
	});

	QUnit.module("내보내기", function (hooks) {
		const { createObjectURL } = URL;
		const { click } = HTMLAnchorElement.prototype;
		let files;
		hooks.beforeEach(function () {
			files = [];
			URL.createObjectURL = function (blob) { files.push({ blob: blob }); return "blob:test"; };
			HTMLAnchorElement.prototype.click = function () { files.at(-1).name = this.download; };
		});
		hooks.afterEach(function () {
			URL.createObjectURL = createObjectURL;
			HTMLAnchorElement.prototype.click = click;
		});

		const HEADER = "timestamp,ingested_at,id,tenant_id,source_type,source,host,severity,category,action,message,src_ip,dst_ip,username,process_name,event_code,tags,attributes"
			.split(",").map(function (name) { return '"' + name + '"'; }).join(",") + "\r\n";
		const FILE = "minisiem-20261224T000000-20261224T000200";

		async function begin(query, kind, items, fields) {
			await (await start(query)).reply(200, result(items || [event(1)], fields));
			$("#export-" + kind).trigger("click");
			return network.take();
		}
		// Blob.text는 BOM을 버린다.
		async function text(file) { return new TextDecoder("utf-8", { ignoreBOM: true }).decode(await file.blob.arrayBuffer()); }
		function message() { return $("#export-result").text(); }
		async function next() {
			while (!network.count()) await new Promise(function (resolve) { setTimeout(resolve, 20); });
			return network.take();
		}

		QUnit.test("JSON은 페이지를 이어도 원문과 같다", async function (assert) {
			const one = '{"id":"1","attributes":{"n":9007199254740993,"f":1.0,"n":2,"s":"],[\\"\\u0000"}}', two = '{"id":"2","attributes":{}}';
			const page = function (items, cursor) { return '{"items":[' + items + '],"total":3,"took_ms":1,"next_cursor":' + JSON.stringify(cursor) + ',"histogram":{},"facets":{}}'; };
			const first = await begin("source=x", "json", null, { total: 3, next_cursor: "화면" });
			assert.deepEqual(first.body, { query: "source=x", ...RANGE, page_size: 1000 }, "처음부터 읽는다");
			assert.true($("#export-csv").prop("disabled") && $("#export-json").prop("disabled"));
			assert.equal(document.activeElement.id, "export-cancel");
			await first.reply(200, page(one + "," + two, "c1"));
			assert.equal($("#export-progress").text(), "2 / 3건");
			const second = network.take();
			assert.deepEqual(second.body, { query: "source=x", ...RANGE, page_size: 1000, cursor: "c1" });
			assert.equal(files.length, 0);
			await second.reply(200, page(one, null));
			assert.equal(await text(files[0]), "[" + one + "," + two + ",\n" + one + "]\n");
			assert.equal(files[0].name, FILE + ".json");
			assert.equal(message(), "이벤트 3건을 모두 저장했습니다.");
			assert.equal(document.activeElement.id, "export-result");
			assert.false($("#export-csv").prop("disabled"));
			assert.true($("#export-cancel").prop("hidden"));
		});

		QUnit.test("CSV는 머리글과 BOM이 한 번이고, 수식을 막고, attributes의 수를 바꾸지 않는다", async function (assert) {
			const first = await begin("", "csv");
			const body = result([event(1, { message: "=1", tags: ["a", "b,c"], attributes: { n: "BIG" } })], { total: 2, next_cursor: "c1" });
			await first.reply(200, JSON.stringify(body).replace('"BIG"', "9007199254740993"));
			await network.take().reply(200, result([event(2, { host: 'a"b\n' })], { total: 2 }));
			const row = function (i, host, message, tags, attributes) {
				return `"2026-12-24T00:01:00.12Z","2026-12-24T00:01:01Z","${event(i).id}","default","auth","sshd","${host}","3","","","${message}","","","","","","${tags}","${attributes}"\r\n`;
			};
			assert.equal(await text(files[0]), "\ufeff" + HEADER + row(1, "", "'=1", '[""a"",""b,c""]', '{""n"":9007199254740993}') + row(2, 'a""b\n', "m2", "", "{}"));
			assert.equal(files[0].name, FILE + ".csv");
			assert.equal(message(), "이벤트 2건을 모두 저장했습니다.");
		});

		QUnit.test("받는 동안 이벤트가 들어와 빠졌으면 경고하고, 파일 이름으로도 알린다", async function (assert) {
			await (await begin("", "json", null, { total: 2 })).reply(200, result([event(1)], { total: 2, next_cursor: "c1" }));
			await network.take().reply(200, result([event(2)], { total: 5 }));
			assert.equal(message(), "이벤트 5건 중 2건을 저장했습니다. 받는 동안 들어온 이벤트가 빠졌습니다. " +
				"이벤트가 계속 들어오는 기간이면 다시 받아도 빠지니, 기간을 직접 지정해 끝 시각을 몇 분 앞으로 잡으세요.");
			assert.equal($("#export-result .state-warning").length, 1);
			assert.equal(files[0].name, FILE + "-partial.json");
		});

		QUnit.test.each("집계와 이어 읽을 수 없는 목록은 받은 만큼과 잘렸는지를 알린다", {
			"그룹 전체": ["| stats count by src_ip", [{ key: "::1", count: 2 }, { key: null, count: 1 }], 3, "그룹 2개를 저장했습니다.", ""],
			"그룹 limit": ["| stats count by host | limit 1", [{ key: "a", count: 2 }], 3, "그룹 1개를 저장했습니다. 1개까지만 받아 그룹이 더 있을 수 있습니다. 더 있는지는 API가 알려 주지 않습니다.", ""],
			"그룹 1,000개": ["| stats count by host", Array(1000).fill({ key: "a", count: 1 }), 1000, "그룹 1,000개를 저장했습니다. 1,000개까지만 받아 그룹이 더 있을 수 있습니다. 더 있는지는 API가 알려 주지 않습니다.", ""],
			"건수 하나": ["| stats count", [{ count: 7 }], 7, "집계 결과를 저장했습니다.", ""],
			"서로 다른 값의 그룹": ["| stats dc(host) by src_ip | sort dc desc", [{ key: "::1", dc: 2 }, { key: null, dc: 1 }], 9, "그룹 2개를 저장했습니다.", ""],
			"서로 다른 값의 수 하나": ["| stats dc(host)", [{ dc: 7 }], 9, "집계 결과를 저장했습니다.", ""],
			"limit": ["x | limit 1", [event(1)], 5, "이벤트 5건 중 검색식의 limit에 따라 앞 1건을 저장했습니다.", ""],
			"limit보다 적음": ["x | limit 9", [event(1)], 1, "이벤트 1건을 모두 저장했습니다.", ""],
			"다른 정렬": ["| sort host asc", [event(1)], 5, "이벤트 5건 중 앞 1건만 저장했습니다. 이 정렬은 이어 받을 수 없습니다. 시각으로 정렬하거나 조건을 더하세요.", "-partial"],
			"다른 정렬 전체": ["| sort host asc", [event(1)], 1, "이벤트 1건을 모두 저장했습니다.", ""],
			"시각 정렬": ["| sort timestamp asc", [event(1)], 1, "이벤트 1건을 모두 저장했습니다.", ""],
		}, async function (assert, [query, items, total, want, suffix]) {
			await (await begin(query, "csv", items)).reply(200, result(items, { total: total }));
			assert.equal(message(), want);
			assert.equal(files[0].name, FILE + suffix + ".csv");
			assert.equal($("#export-result .state-warning").length, suffix ? 1 : 0);
			const lines = (await text(files[0])).split("\r\n");
			if (query === "| stats dc(host)") assert.deepEqual(lines, ['\ufeff"dc"', '"7"', ""]);
			if (query.includes("by src_ip")) assert.deepEqual(lines, [query.includes("dc") ? '\ufeff"src_ip","dc"' : '\ufeff"src_ip","count"', '"::1","2"', '"","1"', ""]);
			if (query === "| stats count") assert.deepEqual(lines, ['\ufeff"count"', '"7"', ""]);
		});

		QUnit.test("결과가 너무 크면 page_size를 줄여 같은 커서부터 잇고, 다시 늘린다", async function (assert) {
			const large = { code: "result_too_large", message: "m", details: {}, request_id: "r" };
			await (await begin("", "json")).reply(200, result([event(1)], { total: 3, next_cursor: "c1" }));
			await network.take().reply(422, large);
			const smaller = network.take();
			assert.deepEqual([smaller.body.page_size, smaller.body.cursor], [250, "c1"]);
			await smaller.reply(200, result([event(2)], { total: 3, next_cursor: "c2" }));
			const larger = network.take();
			assert.deepEqual([larger.body.page_size, larger.body.cursor], [500, "c2"]);
			await larger.reply(503, { ...large, code: "search_memory_limit" });
			for (const size of [125, 31, 7, 1]) {
				const request = network.take();
				assert.equal(request.body.page_size, size);
				await request.reply(422, large);
			}
			assert.true(message().includes("m 파일은 만들지 않았습니다."), "한 건도 읽을 수 없으면 멈춘다");
			// limit이 있으면 page_size를 줄여도 결과가 같다.
			await (await begin("| limit 5", "json")).reply(422, large);
			assert.true(message().includes("처리할 수 없는 결과"));
			// 수 하나도 page_size와 관계없다.
			await (await begin("| stats dc(host)", "json", [{ dc: 1 }])).reply(503, { ...large, code: "search_memory_limit" });
			assert.true(message().includes("m 파일은 만들지 않았습니다."));
			assert.equal(files.length, 0);
		});

		QUnit.test.each("시간이 초과돼도 page_size를 줄여 잇고, 1건에서도 실패하면 알린다", {
			"서버의 상한": [503, { code: "search_timeout", message: "m", details: {}, request_id: "r" }],
			"응답 없음": ["timeout"],
		}, async function (assert, [status, body]) {
			const fail = function (request) { return status === "timeout" ? request.expire() : request.reply(status, body); };
			await (await begin("", "json")).reply(200, result([event(1)], { total: 2, next_cursor: "c1" }));
			for (const size of [1000, 250, 62, 15, 3, 1]) {
				const request = network.take();
				assert.deepEqual([request.body.page_size, request.body.cursor], [size, "c1"]);
				await fail(request);
			}
			assert.equal(network.count() + files.length, 0, "끝없이 반복하지 않는다");
			assert.true(message().includes("파일은 만들지 않았습니다."));
			button("다시 시도").trigger("click");
			const again = network.take();
			assert.deepEqual([again.body.page_size, again.body.cursor], [1, "c1"], "실패한 자리와 크기에서 잇는다");
			await again.reply(200, result([event(2)], { total: 2 }));
			assert.equal(message(), "이벤트 2건을 모두 저장했습니다.");

			await fail(await begin("| limit 5", "json"));
			assert.equal(network.count(), 0, "limit이 있으면 줄여도 같다");
			assert.equal(button("다시 시도").length, 1);
		});

		QUnit.test.each("이어 읽을 수 없는 검색은 시간이 초과돼도 줄이지 않고, 다시 시도하면 처음 크기로 읽는다", {
			"집계": ["| stats count by host", Array(600).fill({ key: "a", count: 1 }), "그룹 600개를 저장했습니다."],
			"다른 정렬": ["| sort host asc", Array(600).fill(event(1)), "이벤트 600건을 모두 저장했습니다."],
		}, async function (assert, [query, items, want]) {
			const fail = { code: "search_timeout", message: "m", details: {}, request_id: "r" };
			let request = await begin(query, "json", items);
			for (const expire of [false, true, false]) { // 한 번 초과한 뒤에도, 이어서 초과한 뒤에도 같다.
				assert.equal(request.body.page_size, 1000);
				await (expire ? request.expire() : request.reply(503, fail));
				assert.equal(network.count() + files.length, 0, "바로 알린다");
				button("다시 시도").trigger("click");
				request = network.take();
			}
			// 크기 때문에 줄이다가 끝내 실패해도 처음 크기로 돌아간다.
			for (const size of [1000, 250, 62, 15, 3, 1]) {
				assert.equal(request.body.page_size, size);
				await request.reply(422, { ...fail, code: "result_too_large" });
				if (size > 1) request = network.take();
			}
			button("다시 시도").trigger("click");
			request = network.take();
			assert.equal(request.body.page_size, 1000);
			await request.reply(200, result(items));
			assert.equal(message(), want);
			assert.equal(files[0].name, FILE + ".json");
		});

		QUnit.test("크기를 줄여 받은 집계는 줄인 수까지라고 알린다", async function (assert) {
			await (await begin("| stats count by host", "json")).reply(422, { code: "result_too_large", message: "m", details: {}, request_id: "r" });
			await network.take().reply(200, result(Array(250).fill({ key: "a", count: 1 })));
			assert.equal(message(), "그룹 250개를 저장했습니다. 250개까지만 받아 그룹이 더 있을 수 있습니다. 더 있는지는 API가 알려 주지 않습니다.");
		});

		QUnit.test("429는 기다렸다 같은 요청을 다시 보내고, 기다리는 중에도 취소한다", async function (assert) {
			const busy = [429, { code: "too_many_requests", message: "m", details: {}, request_id: "r" }, "Retry-After: 1"];
			const first = await begin("", "json");
			await first.reply(...busy);
			assert.equal($("#export-progress").text(), "서버가 바빠 1초 기다리는 중");
			assert.equal(network.count(), 0);
			const again = await next();
			assert.deepEqual(again.body, first.body);
			await again.reply(...busy);
			$("#export-cancel").trigger("click");
			assert.equal(message(), "받기를 취소했습니다. 파일을 만들지 않았습니다.");
			assert.equal($("#export-progress").text(), "");
			await new Promise(function (resolve) { setTimeout(resolve, 1100); });
			assert.equal(network.count() + files.length, 0);
		});

		QUnit.test("429가 30번 이어지면 멈추고 알린다", async function (assert) {
			const { setTimeout } = window;
			window.setTimeout = function (run, ms) { return setTimeout(run, ms === 1000 ? 0 : ms); }; // 요청의 제한 시간은 그대로 둔다.
			try {
				let request = await begin("", "json");
				for (let i = 1; i <= 30; i++) {
					await request.reply(429, { code: "too_many_requests", message: "m", details: {}, request_id: "r" });
					if (i < 30) request = await next();
				}
			} finally {
				window.setTimeout = setTimeout;
			}
			assert.true(message().includes("요청이 몰림"));
			assert.equal(network.count() + files.length, 0);
			assert.equal(button("다시 시도").length, 1);
		});

		QUnit.test("중간에 실패하면 파일을 주지 않고, 다시 시도하면 이어 받는다", async function (assert) {
			await (await begin("", "json")).reply(200, result([event(1)], { total: 2, next_cursor: "c1" }));
			await network.take().reply(503, { code: "search_failed", message: HTML, details: {}, request_id: "r9" });
			assert.equal(files.length, 0);
			assert.true(message().includes(HTML + " 파일은 만들지 않았습니다.") && message().includes("r9"));
			assert.false($("#export-json").prop("disabled"));
			button("다시 시도").trigger("click");
			const again = network.take();
			assert.equal(again.body.cursor, "c1");
			await again.reply(200, result([event(2)], { total: 2 }));
			assert.deepEqual(JSON.parse(await text(files[0])), [event(1), event(2)]);
			assert.equal(message(), "이벤트 2건을 모두 저장했습니다.");
		});

		QUnit.test("취소하거나 검색이 바뀌거나 화면을 떠나면 요청을 멈추고 파일을 주지 않는다", async function (assert) {
			const canceled = await begin("", "csv");
			$("#export-cancel").trigger("click");
			assert.true(canceled.aborted);
			assert.equal(document.activeElement.id, "export-result");
			await canceled.reply(200, result([event(1)]));

			$("#export-csv").trigger("click");
			const changed = network.take();
			const searching = await start("other");
			assert.true(changed.aborted);
			assert.true(message().includes("검색이 바뀌어"));
			assert.true($("#export-csv").prop("disabled"), "새 결과가 오기 전");
			await searching.reply(200, result([event(1)]));

			$("#export-csv").trigger("click");
			const left = network.take();
			await visit("#/blank");
			assert.true(left.aborted);
			await left.reply(200, result([event(1)]));
			assert.equal(files.length, 0);
		});

		QUnit.test("결과가 없거나 검색이 실패하면 받을 수 없고, 페이지를 넘겨도 받기는 이어진다", async function (assert) {
			await (await start("none")).reply(200, result([], { facets: {} }));
			assert.true($("#export-csv").prop("disabled"));
			await (await start("fail")).reply(503, {});
			assert.true($("#export-csv").prop("disabled"));
			const request = await begin("many", "csv", null, { total: 101, next_cursor: "c1" });
			button("다음").trigger("click");
			await network.take().reply(200, result([event(2)], { total: 101 }));
			assert.false(request.aborted);
			assert.true($("#export-csv").prop("disabled"));
			await request.reply(200, result([event(1)]));
			assert.equal(files.length, 1);
		});

		QUnit.test("건수의 상한에서 멈추고 전체와 저장한 건수를 알린다", async function (assert) {
			let request = await begin("", "json");
			const page = result(Array(999).fill({}), { total: 60000, next_cursor: "c" });
			for (let i = 0; i < 50; i++) {
				assert.equal(request.body.page_size, 1000);
				await request.reply(200, page);
				request = network.take();
			}
			assert.equal(request.body.page_size, 50, "상한까지 남은 만큼만 요청한다");
			await request.reply(200, { ...page, items: Array(50).fill({}) });
			assert.equal(JSON.parse(await text(files[0])).length, 50000);
			assert.equal(files[0].name, FILE + "-partial.json");
			assert.true(message().startsWith("이벤트 60,000건 중 앞 50,000건만 저장했습니다. 한 번에 50,000건, 100MiB까지"));
			assert.equal($("#export-result .state-warning").length, 1);
		});

		QUnit.test("크기의 상한을 넘는 페이지는 버리고 멈춘다", async function (assert) {
			let request = await begin("", "json");
			const page = JSON.stringify(result(["가".repeat(14 << 20)], { total: 9, next_cursor: "c" })); // UTF-8로 42MiB
			for (let i = 0; i < 2; i++) {
				await request.reply(200, page);
				request = network.take();
			}
			await request.reply(200, page);
			assert.true(message().startsWith("이벤트 9건 중 앞 2건만"));
			assert.true(files[0].blob.size > 84 << 20 && files[0].blob.size < 100 << 20);
			assert.equal(files[0].name, FILE + "-partial.json");
		});
	});

	QUnit.module("저장된 검색", function () {
		const LIST = "GET /api/v1/saved-searches", SAVE = "POST /api/v1/saved-searches";
		const DOWN = { code: "saved_search_store_failed", message: "처리하지 못했습니다.", details: {}, request_id: "r" };
		const ONE = { id: "s1", name: HTML, query: "host=" + HTML + " | stats count", range: "24h", created_at: RANGE.from };

		function take(name) {
			const request = network.take();
			if (request.name !== name) throw new Error(request.name + "이 왔음, 기대한 것은 " + name);
			return request;
		}

		async function unfold(items) {
			const toggled = new Promise(function (resolve) { $("#search-saved").one("toggle", resolve); });
			$("#search-saved").prop("open", true);
			await toggled;
			if (items) await take(LIST).reply(200, { items: items });
		}

		async function begin(items) {
			await (await start("source=x")).reply(200, result([event(1)]));
			await unfold(items);
		}

		function save(name) {
			$("#saved-name").val(name);
			$("#saved-form").trigger("submit");
		}

		QUnit.test("펼칠 때 읽고, 값은 글자로만 넣고, 누르면 주소가 바뀌어 검색한다", async function (assert) {
			await begin([{ ...ONE, id: "s0", name: "fixed", query: "", range: "custom", ...RANGE }, ONE]);
			assert.equal($("#saved-status").text(), "2개");
			assert.equal($("#saved-list a").last().text(), HTML);
			assert.deepEqual($("#saved-list small").map(function () { return $(this).text(); }).get(),
				[MiniSIEM.format.range(RANGE.from, RANGE.to) + " · 모든 이벤트", "최근 24시간 · " + ONE.query]);
			assert.equal($("#app-root img").length, 0);

			for (const [i, period] of [[1, { range: "24h" }], [0, RANGE]]) {
				if (!$("#search-saved").prop("open")) await unfold([{ ...ONE, id: "s0", name: "fixed", query: "", range: "custom", ...RANGE }, ONE]);
				const changed = hashChanged();
				$("#saved-list a")[i].click();
				await changed;
				const query = i ? ONE.query : "";
				assert.equal(location.hash, MiniSIEM.format.link("search", { q: query, ...period }));
				const request = take("POST /api/v1/events/search");
				assert.equal(request.body.query, query);
				if (!i) assert.deepEqual([request.body.from, request.body.to], [RANGE.from, RANGE.to]);
				assert.equal($("#search-range").val(), i ? "24h" : "custom");
				assert.false($("#search-saved").prop("open"));
				assert.equal(document.activeElement, $("#search-saved summary")[0]);
				await request.reply(200, result([event(1)]));
			}

			// 지금 주소와 같은 것을 골라도 다시 찾는다.
			await unfold([{ ...ONE, query: "", range: "custom", ...RANGE }]);
			$("#saved-list a")[0].click();
			await take("POST /api/v1/events/search").reply(200, result([event(1)]));
		});

		QUnit.test("입력한 검색식과 기간을 저장하고, 두 번 눌러도 한 번만 보낸다", async function (assert) {
			await begin([]);
			assert.equal($("#saved-status").text(), "저장된 검색이 없습니다.");
			$("#search-q").val("host=(");
			save("내 검색");
			$("#saved-form").trigger("submit");
			let request = take(SAVE);
			assert.equal(network.count(), 0);
			assert.deepEqual(request.body, { name: "내 검색", query: "host=(", range: "custom", ...RANGE });
			await request.reply(400, { code: "invalid_query", message: "m", details: { position: 6, reason: HTML }, request_id: "r" });
			assert.equal($("#saved-error p").text(), "6번째 글자: " + HTML);
			assert.equal($("#saved-error mark").text(), "(");
			assert.equal($("#search-q").attr("aria-invalid"), "true");
			assert.equal($("#search-table tbody tr").length, 1, "검색 결과는 그대로다");

			$("#search-q").val("host=a");
			$("#search-range").val("7d").trigger("change");
			$("#saved-form").trigger("submit");
			request = take(SAVE);
			assert.deepEqual(request.body, { name: "내 검색", query: "host=a", range: "7d" });
			await request.reply(201, { ...ONE, name: "내 검색" });
			assert.equal($("#search-q").attr("aria-invalid"), undefined);
			assert.equal($("#saved-name").val(), "");
			await take(LIST).reply(200, { items: [ONE] });
			assert.equal($("#saved-status").text(), "'내 검색' 검색을 저장했습니다.");
			assert.equal($("#saved-list li").length, 1);
			assert.equal($("#saved-error").children().length, 0);
		});

		QUnit.test("읽을 수 없는 기간은 보내지 않는다", async function (assert) {
			await begin([]);
			$("#search-from").val("");
			save("x");
			assert.equal(network.count(), 0);
			assert.equal($("#search-error strong").text(), "기간을 읽을 수 없음");
		});

		QUnit.test("같은 이름과 틀린 이름을 알리고 입력을 남긴다", async function (assert) {
			await begin([ONE]);
			save(HTML);
			await take(SAVE).reply(409, { code: "saved_search_exists", message: "같은 이름이 있습니다.", details: {}, request_id: "r" });
			assert.equal($("#saved-error strong").text(), "'" + HTML + "' 검색을 저장하지 못함");
			assert.equal($("#saved-name").val(), HTML);
			$("#saved-form").trigger("submit");
			await take(SAVE).reply(400, { code: "invalid_saved_search", message: "m", details: { errors: [{ field: "name", message: "too long" }] }, request_id: "r" });
			assert.equal($("#saved-error p").last().text(), "이름: too long");
			assert.equal($("#saved-list li").length, 1);
		});

		QUnit.test("실패해도 검색은 된다", async function (assert) {
			await begin();
			await take(LIST).reply(503, DOWN);
			assert.equal($("#saved-error strong").text(), "저장된 검색을 읽지 못함");
			assert.equal($("#search-table tbody tr").length, 1);
			submit("source=y");
			await hashChanged();
			await take("POST /api/v1/events/search").reply(200, result([event(1), event(2)]));
			assert.equal($("#search-table tbody tr").length, 2);
			button("다시 시도").trigger("focus").trigger("click");
			assert.equal(document.activeElement.id, "saved-status");
			await take(LIST).reply(200, { items: [ONE] });
			assert.equal($("#saved-error").children().length, 0);

			// 응답을 받지 못했으면 저장됐는지 목록으로 확인한다.
			save("x");
			await take(SAVE).reply(503, DOWN);
			assert.equal($("#saved-error strong").text(), "'x' 검색이 저장됐는지 알 수 없음");
			await take(LIST).reply(200, { items: [ONE] });
			assert.equal($("#saved-error strong").length, 1);
		});

		QUnit.test("다시 펼치면 앞의 읽기 오류를 지운다", async function (assert) {
			await begin();
			await take(LIST).reply(503, DOWN);
			for (const status of [503, 200]) {
				$("#search-saved").prop("open", false);
				await new Promise(function (resolve) { $("#search-saved").one("toggle", resolve); });
				await unfold();
				assert.equal($("#saved-error").children().length, 0);
				await take(LIST).reply(status, status === 200 ? { items: [ONE] } : DOWN);
				assert.equal($("#saved-error").children().length, status === 200 ? 0 : 1);
			}
		});

		QUnit.test("접은 동안 실패한 저장의 안내는 다시 펼쳐도 남는다", async function (assert) {
			await begin([]);
			save("x");
			$("#search-saved").prop("open", false);
			await new Promise(function (resolve) { $("#search-saved").one("toggle", resolve); });
			await take(SAVE).reply(409, { code: "saved_search_exists", message: "같은 이름이 있습니다.", details: {}, request_id: "r" });
			await unfold([ONE]);
			assert.equal($("#saved-error strong").text(), "'x' 검색을 저장하지 못함");
		});

		QUnit.test("저장을 기다리는 동안 새로 입력한 이름은 남긴다", async function (assert) {
			await begin([]);
			save("first");
			$("#saved-name").val("second");
			await take(SAVE).reply(201, { ...ONE, name: "first" });
			await take(LIST).reply(200, { items: [ONE] });
			assert.equal($("#saved-name").val(), "second");
			assert.equal($("#saved-status").text(), "'first' 검색을 저장했습니다.");
		});

		QUnit.test("화면을 떠난 뒤의 저장 실패도 알리고, 목록을 읽는 요청은 취소한다", async function (assert) {
			await begin([]);
			save("x");
			const request = take(SAVE);
			await visit("#/blank");
			assert.false(request.aborted);
			await request.reply(409, { code: "saved_search_limit", message: "수를 넘었습니다.", details: { max: 100 }, request_id: "r" });
			assert.true($("#app-reports").text().includes("'x' 검색을 저장하지 못함"));
			$("#app-reports button").trigger("click");

			await begin();
			const list = take(LIST);
			await visit("#/blank");
			assert.true(list.aborted);
		});

		QUnit.test("삭제는 확인을 거치고, 실패하면 남고, 이미 지워졌으면 끝낸다", async function (assert) {
			await begin([ONE]);
			const ask = function () { $("#saved-list button").trigger("focus").trigger("click"); };
			ask();
			assert.true($("#saved-delete-dialog")[0].open);
			assert.equal(document.activeElement.id, "saved-delete-cancel");
			assert.equal($("#saved-delete-name").text(), "'" + HTML + "'");
			$("#saved-delete-cancel").trigger("click");
			assert.false($("#saved-delete-dialog")[0].open);
			assert.equal(network.count(), 0);

			ask();
			$("#saved-delete-confirm").trigger("click");
			await take("DELETE /api/v1/saved-searches/s1").reply(503, DOWN);
			assert.equal($("#saved-delete-error strong").text(), "'" + HTML + "' 검색이 삭제됐는지 알 수 없음");
			assert.equal($("#saved-list li").length, 1);
			$("#saved-delete-confirm").trigger("click");
			await take("DELETE /api/v1/saved-searches/s1").reply(404, { code: "saved_search_not_found", message: "없음", details: {}, request_id: "r" });
			assert.false($("#saved-delete-dialog")[0].open);
			assert.equal(document.activeElement.id, "saved-status");
			await take(LIST).reply(200, { items: [] });
			assert.equal($("#saved-status").text(), "'" + HTML + "' 검색을 삭제했습니다.");
			assert.equal($("#saved-list li").length, 0);
		});

		QUnit.test("삭제를 묻는 중에 주소가 바뀌면 창을 닫는다", async function (assert) {
			await begin([ONE]);
			$("#saved-list button").trigger("click");
			await (await start("source=other")).reply(200, result([event(1)]));
			assert.false($("#saved-delete-dialog")[0].open);
		});

		QUnit.test("저장과 삭제는 내보내기를 멈추지 않고, 다른 검색을 열면 취소하고 알린다", async function (assert) {
			await begin([ONE]);
			$("#export-json").trigger("click");
			const exporting = take("POST /api/v1/events/search");
			save("x");
			await take(SAVE).reply(201, ONE);
			await take(LIST).reply(200, { items: [ONE] });
			$("#saved-list button").trigger("click");
			$("#saved-delete-confirm").trigger("click");
			await take("DELETE /api/v1/saved-searches/s1").reply(204, "");
			await take(LIST).reply(200, { items: [ONE] });
			assert.false(exporting.aborted);
			assert.false($("#export-cancel").prop("hidden"));

			const changed = hashChanged();
			$("#saved-list a")[0].click();
			await changed;
			assert.true(exporting.aborted);
			assert.true($("#export-result").text().includes("받기를 취소했습니다"));
			await take("POST /api/v1/events/search").reply(200, result([event(1)]));
		});
	});

	QUnit.module("옆 상세", function (hooks) {
		const { matchMedia } = window;
		let wide;
		hooks.beforeEach(function () {
			wide = Object.assign(new EventTarget(), { matches: true });
			window.matchMedia = function (query) { return query === "(min-width: 1280px)" ? wide : matchMedia.call(window, query); };
		});
		hooks.afterEach(function () { window.matchMedia = matchMedia; });

		const drawer = function () { return $("#event-drawer")[0]; };
		const times = function () { return $("#search-table .time"); };
		// 연 줄의 표시가 붙은 줄의 번호들
		const marked = function () { return times().map(function (i) { return $(this).attr("aria-current") === "true" ? i : null; }).get(); };
		const detail = function (i) { return event(i, { message: "detail" + i, raw: {} }); };
		const later = function () { return new Promise(function (resolve) { setTimeout(resolve, 20); }); }; // 늦게 오는 close 이벤트를 기다린다.
		const mouse = function (i) { times().eq(i).trigger($.Event("click", { detail: 1 })); };
		const esc = function (el) { el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); };
		function cross(matches) {
			wide.matches = matches;
			wide.dispatchEvent(new Event("change"));
		}
		let started = 0;
		async function three() {
			await (await start("side" + ++started)).reply(200, result([event(1), event(2), event(3)], { total: 101, next_cursor: "c1" }));
		}
		// 줄을 열고 상세의 요청을 돌려준다.
		function open(i) {
			times().eq(i).trigger("click");
			return network.take();
		}

		QUnit.test("열면 모달이 아니고 연 줄을 표시한다", async function (assert) {
			await three();
			const request = open(1);
			assert.true(drawer().open);
			assert.false(drawer().matches(":modal"));
			assert.deepEqual(marked(), [1]);
			assert.equal($("#event-position").text(), "2 / 3");
			assert.equal(document.activeElement.id, "event-close", "키보드로 열면 닫기로 간다");
			await request.reply(200, detail(2));
			assert.true($("#event-body").text().includes("detail2"));
			assert.equal($("#search-narrow-note").length, 1);
			assert.deepEqual($("#search-table th").map(function () { return this.className; }).get().slice(0, 3), ["", "col-severity", "col-source_type"]);
		});

		QUnit.test("좁으면 모달로 연다", async function (assert) {
			wide.matches = false;
			await three();
			mouse(0);
			network.take();
			assert.true(drawer().matches(":modal"));
			assert.equal(document.activeElement.id, "event-close", "모달은 마우스로 열어도 focus를 옮긴다");
			$(drawer()).trigger("click");
			assert.false(drawer().open, "바깥을 누르면 닫힌다");
		});

		QUnit.test("다른 줄로 바꾸면 앞 요청을 끊고, 늦게 온 응답은 본문을 덮지 않는다", async function (assert) {
			await three();
			mouse(0);
			assert.equal(document.activeElement, times()[0], "마우스로 열면 focus가 줄에 남는다");
			const first = network.take();
			mouse(2);
			assert.true(first.aborted);
			assert.deepEqual(marked(), [2]);
			assert.equal($("#event-position").text(), "3 / 3");
			assert.equal(document.activeElement, times()[2]);
			const second = network.take();
			assert.true(second.name.includes(event(3).id));
			await first.reply(200, detail(1));
			assert.false($("#event-body").text().includes("detail1"));
			await second.reply(200, detail(3));
			assert.true($("#event-body").text().includes("detail3"));
			$(drawer()).trigger("click");
			assert.true(drawer().open, "옆 상세는 자신을 눌러도 닫히지 않는다");
		});

		QUnit.test("앞뒤 버튼은 이 페이지 안에서만 옮긴다", async function (assert) {
			await three();
			await open(1).reply(200, detail(2));
			$("#event-next").trigger("focus").trigger("click");
			assert.true(network.take().name.includes(event(3).id));
			assert.equal($("#event-position").text(), "3 / 3");
			assert.deepEqual(marked(), [2]);
			assert.true($("#event-next").prop("disabled"));
			assert.equal(document.activeElement.id, "event-close", "눌러서 disabled가 되면 닫기로 간다");
			$("#event-prev").trigger("focus").trigger("click");
			assert.true(network.take().name.includes(event(2).id));
			assert.equal(document.activeElement.id, "event-prev", "focus는 누른 버튼에 남는다");
			assert.false($("#event-next").prop("disabled"));
			$("#event-prev").trigger("click");
			assert.true(network.take().name.includes(event(1).id));
			assert.equal($("#event-position").text(), "1 / 3");
			assert.true($("#event-prev").prop("disabled"));
			assert.equal(document.activeElement.id, "event-close");
			assert.equal(network.count(), 0, "페이지를 넘기는 요청이 없다");
		});

		QUnit.test("닫으면 보던 줄로 돌아가고 본문을 비우고 요청을 끊는다", async function (assert) {
			await three();
			await open(0).reply(200, detail(1));
			$("#event-next").trigger("focus").trigger("click");
			const request = network.take();
			$("#event-close").trigger("focus").trigger("click");
			assert.false(drawer().open);
			assert.true(request.aborted);
			assert.equal(document.activeElement, times()[1], "처음 누른 줄이 아니라 보던 줄");
			assert.deepEqual(marked(), []);
			assert.equal($("#event-body").children().length, 0);
			await later();
			assert.equal($("#event-body").children().length, 0);
		});

		QUnit.test("결과가 바뀌면 닫는다", async function (assert) {
			const acts = {
				"다음 페이지": function () { button("다음").trigger("click"); },
				"페이지 크기": function () { $("#search-size").val("50").trigger("change"); },
				"새 검색": async function () {
					const changed = hashChanged();
					submit("other");
					await changed;
				},
				"상세의 관련 검색": async function () {
					const changed = hashChanged();
					$("#event-body ul a")[0].click();
					await changed;
				},
			};
			for (const name of Object.keys(acts)) {
				await three();
				await open(0).reply(200, event(1, { username: "kim", raw: {} }));
				$("#event-next").trigger("focus").trigger("click");
				const reading = network.take();
				const link = name === "상세의 관련 검색"; // 링크는 다 읽은 뒤에 있다.
				if (link) await reading.reply(200, event(2, { username: "kim", raw: {} }));
				await acts[name]();
				assert.false(drawer().open, name);
				if (!link) assert.true(reading.aborted, name + ": 읽던 요청을 끊는다");
				assert.equal($("#event-body").children().length, 0, name + ": 본문을 비운다");
				await network.take().reply(200, result([event(4)]));
				assert.equal(document.activeElement.id, "search-status", name + ": 상세 안에 있던 focus는 상태 글로 간다");
				assert.deepEqual(marked(), []);
			}
		});

		QUnit.test("결과가 그대로면 닫지 않는다", async function (assert) {
			await three();
			await open(1).reply(200, detail(2));
			$("#search-columns input").first().prop("checked", false).trigger("change");
			assert.true(drawer().open);
			assert.deepEqual(marked(), [1], "새로 그린 줄에 표시가 다시 붙는다");
			assert.true($("#event-body").text().includes("detail2"));
			$("#search-facets > summary").trigger("click");
			$("#search-help > summary").trigger("click");
			assert.true(drawer().open);
			assert.equal(network.count(), 0);
		});

		QUnit.test("Esc는 상세와 표 안에서만 닫는다", async function (assert) {
			await three();
			mouse(0);
			network.take();
			for (const el of [$("#search-q")[0], $("#search-size")[0], $("#search-columns > summary")[0], $("#export-csv")[0]]) esc(el);
			assert.true(drawer().open);
			esc(times()[2]);
			assert.false(drawer().open, "표 안");
			assert.equal(document.activeElement, times()[0], "보던 줄로 간다");
			open(1);
			esc($("#event-close")[0]);
			assert.false(drawer().open, "상세 안");
			assert.equal(document.activeElement, times()[1]);
		});

		QUnit.test("폭이 경계를 넘으면 같은 이벤트를 다시 열고, 다시 읽지 않는다", async function (assert) {
			await three();
			await open(1).reply(200, detail(2));
			$("#event-next").trigger("focus");
			cross(false);
			assert.true(drawer().matches(":modal"));
			await later();
			assert.true(drawer().open, "늦게 온 close 이벤트가 닫지 않는다");
			assert.true($("#event-body").text().includes("detail2"));
			assert.deepEqual(marked(), [1]);
			assert.equal($("#event-position").text(), "2 / 3");
			assert.equal(document.activeElement.id, "event-next", "상세 안의 focus는 그대로다");
			cross(true);
			assert.true(drawer().open);
			assert.false(drawer().matches(":modal"));
			await later();
			assert.true($("#event-body").text().includes("detail2"));
			assert.equal(document.activeElement.id, "event-next");
			assert.equal(network.count(), 0);

			times().eq(2).trigger("focus");
			cross(false);
			assert.equal(document.activeElement.id, "event-close", "모달 밖에 focus가 남지 않는다");
			await later();
		});

		// 나중에 연 모달이 맨 위에 놓인다. 다시 열면 상세가 로그인 창을 덮어 로그인하지 않은 사람에게 앞의 이벤트가 보인다.
		QUnit.test("다른 모달이 떠 있을 때 폭이 경계를 넘으면 다시 열지 않고 닫는다", async function (assert) {
			for (const [id, matches] of [["login-dialog", false], ["saved-delete-dialog", false], ["login-dialog", true]]) {
				wide.matches = !matches;
				await three();
				await open(1).reply(200, detail(2));
				assert.true($("#event-body").text().includes("detail2"), "앞 이벤트의 값이 본문에 있다");
				const other = document.getElementById(id);
				other.showModal();
				const inside = document.activeElement;
				assert.true(other.contains(inside));
				cross(matches);
				assert.false(drawer().open, id + ": 상세를 닫는다");
				assert.equal($("#event-body").children().length, 0, id + ": 본문을 비운다");
				assert.deepEqual(marked(), []);
				assert.equal(document.activeElement, inside, id + ": focus는 그 창 안에 그대로다");
				await later();
				assert.false(drawer().open);
				other.close();
			}
		});

		QUnit.test("읽는 중에 폭이 경계를 넘어도 요청이 이어진다", async function (assert) {
			await three();
			const request = open(1);
			cross(false);
			await later();
			cross(true);
			await later();
			assert.false(request.aborted);
			await request.reply(200, detail(2));
			assert.true($("#event-body").text().includes("detail2"));

			// 닫혀 있으면 폭이 바뀌어도 열지 않는다.
			$("#event-close").trigger("click");
			cross(false);
			assert.false(drawer().open);
		});

		QUnit.test("화면을 떠나면 닫고 폭을 더 듣지 않는다", async function (assert) {
			await three();
			const request = open(0);
			const old = drawer();
			let removed = 0;
			wide.removeEventListener = function (type, listener) { removed++; EventTarget.prototype.removeEventListener.call(this, type, listener); };
			await visit("#/blank");
			assert.true(request.aborted);
			assert.false(old.open);
			assert.equal(removed, 1);
			cross(false);
			assert.false(old.open);
		});
	});
});
