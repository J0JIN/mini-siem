QUnit.module("format.js", function () {
	const { condition, addCondition, groupQuery, splitQuery, prettyJSON, jsonMembers, jsonItems, csvRow, time, clip, link } = MiniSIEM.format;

	QUnit.test.each("값에서 조건을 만든다", [
		["source_type", "auth", "source_type=auth"],
		["severity", 4, "severity=4"],
		["src_ip", "10.0.0.8", "src_ip=10.0.0.8"],
		["src_ip", "2001:db8::1", "src_ip=2001:db8::1"],
		["src_ip", null, 'src_ip=""'],
		["host", "", 'host=""'],
		["username", 'a "b" \\ c', 'username="a \\"b\\" \\\\ c"'],
		["username", "AND", 'username="AND"'],
		["username", "x|y\nz", 'username="x|y\nz"'],
		["action", "<b>", 'action="<b>"'],
		["host", "호스트", 'host="호스트"'],
		["attributes.http.status", "200", "attributes.http.status=200"],
		["attributes.한글-_@1", "true", "attributes.한글-_@1=true"],
		["message", "a".repeat(4088), "message=" + "a".repeat(4088)],
		// 만들 수 없는 값
		["message", "a".repeat(4089), null],
		["message", "가".repeat(1400), null],
		["tenant_id", "default", null],
		["raw", "x", null],
		["attributes", "x", null],
		["attributes.a b", "x", null],
		["attributes.a..b", "x", null],
		["attributes.`a`", "x", null],
		["attributes.__special_subcolumn", "x", null],
		["attributes." + Array(33).fill("a").join("."), "x", null],
	], function (assert, [field, value, want]) {
		assert.equal(condition(field, value), want);
	});

	QUnit.test.each("조건을 명령 앞에 더한다", [
		["", "a=1", "a=1"],
		["a=1", "b=2", "a=1 b=2"],
		["a=1 b=2", "a=1", "a=1 b=2"],
		["  a=1  | stats count by x", "b=2", "  a=1 b=2 | stats count by x"],
		["| limit 5", "b=2", "b=2 | limit 5"],
		['m="x | y" | limit 5', "b=2", 'm="x | y" b=2 | limit 5'],
		['m="\\"|"', "b=2", 'm="\\"|" b=2'],
		['"see b=2 there"', "b=2", '"see b=2 there" b=2'], // 문구 안의 같은 글자는 조건이 아니다.
		["a".repeat(4093), "b=2", null],
		// OR가 괄호 밖에 있으면 식 전체를 묶어 뜻을 지킨다.
		["a=1 OR c=3", "b=2", "(a=1 OR c=3) b=2"],
		[" a=1 or c=3 d=4 | stats count by x", "b=2", "(a=1 or c=3 d=4) b=2 | stats count by x"],
		["(a=1 OR c=3)OR(d=4)", "b=2", "((a=1 OR c=3)OR(d=4)) b=2"],
		["(a=1 OR c=3) b=2", "d=4", "(a=1 OR c=3) b=2 d=4"],
		["NOT (a=1 OR c=3)", "b=2", "NOT (a=1 OR c=3) b=2"],
		["NOT a=1", "b=2", "NOT a=1 b=2"],
		// 따옴표 안의 글자는 문법이 아니다.
		['"a OR b" "OR" m="(" n=")"', "b=2", '"a OR b" "OR" m="(" n=")" b=2'],
		['m="(\\"" OR n=")"', "b=2", '(m="(\\"" OR n=")") b=2'],
		// 이미 모든 결과에 걸린 조건만 더하지 않는다.
		["(a=1 OR c=3) b=2", "b=2", "(a=1 OR c=3) b=2"],
		["a=1 OR b=2", "b=2", "(a=1 OR b=2) b=2"],
		["(a=1 OR b=2)", "b=2", "(a=1 OR b=2) b=2"],
		["not b=2 a=1", "b=2", "not b=2 a=1 b=2"],
		["a=1 OR " + "(".repeat(31) + "c" + ")".repeat(31), "b=2", "(a=1 OR " + "(".repeat(31) + "c" + ")".repeat(31) + ") b=2"],
		["a=1 OR " + "(".repeat(32) + "c" + ")".repeat(32), "b=2", null], // 서버는 괄호를 32겹까지 받는다.
	], function (assert, [query, extra, want]) {
		assert.equal(addCondition(query, extra), want);
	});

	const HASHED = "username sha256:" + "0a".repeat(32);
	QUnit.test.each("규칙의 검색식에 그룹을 더한다", [
		["a=1", "", "a=1"],
		["a=1", "src_ip=::1", "a=1 src_ip=::1"],
		["", "src_ip=::1", "src_ip=::1"],
		['username="a b" x', 'username="a b"', 'username="a b" x'],
		["a=1", 'username="k \\"|\\" sha256:' + "0a".repeat(32) + '"', 'a=1 username="k \\"|\\" sha256:' + "0a".repeat(32) + '"'],
		["a=1", HASHED, null],
		[Array(49).fill("a").join(" "), "b=1", Array(49).fill("a").join(" ") + " b=1"],
		[Array(50).fill("a").join(" "), "b=1", null], // 서버는 조건을 50개까지 받는다.
		[Array(50).fill("a").join(" "), "", Array(50).fill("a").join(" ")],
		["a".repeat(4093), "b=1", null],
		["a=1 OR c=3", "b=1", "(a=1 OR c=3) b=1"],
		["a=1 OR c=3", "", "a=1 OR c=3"],
		[Array(49).fill("(a)").join(" OR "), "b=1", "(" + Array(49).fill("(a)").join(" OR ") + ") b=1"], // 괄호와 OR는 조건이 아니다.
		[Array(50).fill("a").join(" OR "), "b=1", null],
	], function (assert, [query, key, want]) {
		assert.equal(groupQuery(query, key), want);
	});

	QUnit.test("명령을 나눈다", function (assert) {
		assert.deepEqual(splitQuery('a="|" b | stats count | limit 1'), { terms: ['a="|"', "b"], filter: 'a="|" b', commands: "| stats count | limit 1" });
	});

	QUnit.test("JSON 원문의 수, 겹친 키, 이스케이프를 바꾸지 않는다", function (assert) {
		const raw = '{"n":9007199254740993,"f":1.0,"n":2,"s":"a\\"{,\\\\","e":{},"l":[],"o":{"x":[1,{"y":null}]}}';
		assert.equal(prettyJSON(raw), `{
  "n": 9007199254740993,
  "f": 1.0,
  "n": 2,
  "s": "a\\"{,\\\\",
  "e": {},
  "l": [],
  "o": {
    "x": [
      1,
      {
        "y": null
      }
    ]
  }
}`);
		assert.deepEqual(jsonMembers(raw), [["n", "9007199254740993"], ["f", "1.0"], ["n", "2"], ["s", '"a\\"{,\\\\"'],
			["e", "{}"], ["l", "[]"], ["o", '{"x":[1,{"y":null}]}']]);
		assert.deepEqual(jsonMembers("{}"), []);
	});

	QUnit.test("배열 원문을 값마다 나눈다", function (assert) {
		assert.deepEqual(jsonItems('[{"a":[1,{"b":"],"}],"n":9007199254740993,"n":1.0}, 2 ,"x,y",[],{}]'),
			['{"a":[1,{"b":"],"}],"n":9007199254740993,"n":1.0}', "2", '"x,y"', "[]", "{}"]);
		assert.deepEqual(jsonItems("[]"), []);
	});

	QUnit.test.each("CSV의 칸", [
		["a", '"a"'], [3, '"3"'], ["", '""'], [null, '""'], [undefined, '""'],
		['a,"b"\r\n;c', '"a,""b""\r\n;c"'],
		// 수식으로 읽힐 값
		["=1+1", `"'=1+1"`], ["+1", `"'+1"`], ["-1", `"'-1"`], ["@SUM(A1)", `"'@SUM(A1)"`], ['="x"', `"'=""x"""`],
		[" =1", `"' =1"`], ["\t=1", `"'\t=1"`], ["\r\n=1", `"'\r\n=1"`], ["\u00a0\ufeff\u200b\u0000=1", `"'\u00a0\ufeff\u200b\u0000=1"`], ["＝1", `"'＝1"`],
		// 수식이 아닌 값은 바꾸지 않는다.
		["a=1", '"a=1"'], ["  a", '"  a"'], ["'=1", `"'=1"`], ['{"a":"=1"}', '"{""a"":""=1""}"'], ["2001:db8::1", '"2001:db8::1"'],
	], function (assert, [value, want]) {
		assert.equal(csvRow([value]), want + "\r\n");
		assert.equal(csvRow(["x", value]), '"x",' + want + "\r\n");
	});

	QUnit.test("이벤트의 최대 크기인 문자열도 처리한다", function (assert) {
		const raw = JSON.stringify({ s: "\\".repeat(128 << 10), t: "a".repeat(256 << 10) });
		assert.equal(prettyJSON(raw).length, raw.length + 9); // 줄바꿈 3개, 들여쓰기 4칸, 콜론 뒤 공백 2개
	});

	QUnit.test("시각은 브라우저 시간대로, 해석할 수 없으면 그대로", function (assert) {
		const at = new Date(2026, 0, 2, 3, 4, 5, 6);
		assert.equal(time(at.toISOString()), "2026-01-02 03:04:05.006");
		assert.equal(time("<b>"), "<b>");
	});

	QUnit.test("긴 값은 문자 중간에서 자르지 않는다", function (assert) {
		assert.equal(clip("a".repeat(299) + "😀"), "a".repeat(299) + "…");
		assert.equal(clip("짧은 값"), "짧은 값");
	});

	QUnit.test("심각도는 숫자와 이름이고, 단계마다 표시가 다르다", function (assert) {
		const marks = [5, 4, 3, 2, 1, 9].map(function (n) { return MiniSIEM.format.severity(n)[0]; });
		assert.deepEqual(marks.map(function (el) { return el.textContent; }), ["5 치명", "4 높음", "3 보통", "2 낮음", "1 정보", "9 "]);
		assert.deepEqual(marks.map(function (el) { return el.className; }),
			["severity severity-5", "severity severity-4", "severity severity-3", "severity severity-2", "severity severity-1", "severity severity-9"]);
	});

	// ---- 막대그래프 ----

	function chart(data, from, to) {
		const made = MiniSIEM.format.histogram(null, "안내");
		made.$el.appendTo("#qunit-fixture");
		made.draw(data, from, to);
		const $bars = made.$el.find(".histogram-bars");
		return { $el: made.$el, $bars: $bars, idle: made.$el.find(".histogram-readout").text(),
			at: function (key) { $bars.trigger("focus").trigger($.Event("keydown", { key: key })); return made.$el.find(".histogram-readout").text(); } };
	}
	function local(...times) { return MiniSIEM.format.range(...times); }

	QUnit.test("막대그래프: 양 끝의 막대는 실제로 센 구간을 적고 빗금으로 그린다", function (assert) {
		const half = { interval_seconds: 1800, buckets: ["09:00", "09:30", "10:00"].map(function (at, i) { return { start: "2026-12-24T" + at + ":00Z", count: [5, 9, 9][i] }; }) };
		const from = "2026-12-24T09:10:06Z", to = "2026-12-24T10:10:06Z";
		const c = chart(half, from, to);
		assert.deepEqual(c.$bars.children().map(function () { return this.className; }).get(), ["part", "", "part"]);
		// 내림해서 19분으로 적으면 실제보다 짧다.
		assert.equal(c.at("Home"), local(from, "2026-12-24T09:30:00Z") + " · 5건 · 부분 구간(30분 중 19분 54초)");
		assert.equal(c.$bars.attr("aria-valuetext"), c.at("Home"), "낭독기에도 같은 글이다");
		assert.equal(c.at("ArrowRight"), local("2026-12-24T09:30:00Z", "2026-12-24T10:00:00Z") + " · 9건");
		assert.equal(c.at("End"), local("2026-12-24T10:00:00Z", to) + " · 9건 · 부분 구간(30분 중 10분 6초)");
		// 최대가 여러 막대면 가장 새 것이다.
		assert.equal(c.idle, "구간 30분 · 최대 9건(" + local("2026-12-24T10:00:00Z").slice(5, 16) + " · 부분 구간) · 안내");
		assert.deepEqual([c.$el.find(".histogram-legend").prop("hidden"), c.$el.find(".histogram-legend").text()], [false, "빗금은 조회 범위에 일부만 든 구간"]);
		assert.equal(parseFloat(c.$el.find(".histogram-peak")[0].style.left).toFixed(2), "83.33", "셋째 막대의 가운데");
		assert.false(c.$el.find(".histogram-peak").prop("hidden"));
		assert.deepEqual(c.$el.find(".histogram-level span").map(function () { return $(this).text(); }).get(), ["9", "4.5"], "맨 위와 가운데의 값. 가운데의 선은 꼭 절반의 자리다");

		// 1분에 못 미치면 초로, 분이 딱 떨어지면 분만 적는다.
		const short = chart({ interval_seconds: 60, buckets: [{ start: "2026-12-24T09:00:00Z", count: 1 }, { start: "2026-12-24T09:01:00Z", count: 0 }] }, "2026-12-24T09:00:30Z", "2026-12-24T09:01:30Z");
		assert.true(short.at("Home").endsWith(" · 1건 · 부분 구간(1분 중 30초)"));
		assert.true(chart(half, "2026-12-24T09:20:00Z", to).at("Home").endsWith("부분 구간(30분 중 10분)"));
		// 올린 길이가 전체와 같으면 "30분 중 30분"이라 하지 않는다.
		assert.true(chart(half, "2026-12-24T09:00:00.400Z", to).at("Home").endsWith(" · 부분 구간"));
		assert.true(chart(half, "2026-12-24T09:00:01.400Z", to).at("Home").endsWith(" · 부분 구간(30분 중 29분 59초)"));
		const six = { interval_seconds: 21600, buckets: [{ start: "2026-12-24T06:00:00Z", count: 1 }, { start: "2026-12-24T12:00:00Z", count: 1 }] };
		assert.true(chart(six, "2026-12-24T06:10:00Z", "2026-12-24T18:00:00Z").at("Home").endsWith("부분 구간(6시간 중 5시간 50분)"));
	});

	QUnit.test("막대그래프: 조회 범위가 막대의 경계에 맞으면 빗금이 없고, 모두 0건이면 최고점이 없다", function (assert) {
		const buckets = [{ start: "2026-12-24T09:00:00Z", count: 3 }, { start: "2026-12-24T09:30:00Z", count: 1 }];
		const even = chart({ interval_seconds: 1800, buckets: buckets }, "2026-12-24T09:00:00Z", "2026-12-24T10:00:00Z");
		assert.equal(even.$bars.children(".part").length, 0);
		assert.true(even.$el.find(".histogram-legend").prop("hidden"));
		assert.equal(even.idle, "구간 30분 · 최대 3건(" + local("2026-12-24T09:00:00Z").slice(5, 16) + ") · 안내");
		assert.equal(even.at("End"), local("2026-12-24T09:30:00Z", "2026-12-24T10:00:00Z") + " · 1건");
		// 범위를 주지 않으면 막대 전체를 센 것으로 본다.
		assert.equal(chart({ interval_seconds: 1800, buckets: buckets }).$bars.children(".part").length, 0);

		const none = chart({ interval_seconds: 1800, buckets: buckets.map(function (b) { return { ...b, count: 0 }; }) }, "2026-12-24T09:00:00Z", "2026-12-24T10:00:00Z");
		assert.equal(none.idle, "구간 30분 · 최대 0건 · 안내");
		assert.true(none.$el.find(".histogram-peak").prop("hidden"));
		assert.true(none.$el.find(".histogram-level.half").prop("hidden"));
	});

	QUnit.test("막대그래프: 눈금은 조회 범위 안의 시각에 놓이고 낭독기에는 숨긴다", function (assert) {
		const HOUR = 3600 * 1000, from = Date.parse("2026-12-23T03:10:06Z"), to = from + 24 * HOUR;
		const buckets = [];
		for (let at = Math.floor(from / (HOUR / 2)) * (HOUR / 2); at < to; at += HOUR / 2) buckets.push({ start: new Date(at).toISOString(), count: 1 });
		const $ticks = chart({ interval_seconds: 1800, buckets: buckets }, new Date(from).toISOString(), new Date(to).toISOString()).$el.find(".histogram-ticks");
		assert.equal($ticks.attr("aria-hidden"), "true");
		const marks = $ticks.children().get(), first = Date.parse(buckets[0].start), width = buckets.length * HOUR / 2;
		assert.equal(marks.length, 6, "24시간은 4시간마다");
		// style의 값은 소수 넷째 자리에서 잘린다. 분으로 맞춘다.
		const times = marks.map(function (el) { return Math.round((first + parseFloat(el.style.left) / 100 * width) / 60000) * 60000; });
		for (const at of times) {
			assert.true(at >= from && at <= to, "조회 범위 안이다");
			assert.deepEqual([new Date(at).getHours() % 4, new Date(at).getMinutes()], [0, 0], "브라우저 시각의 눈금이다");
		}
		// 날짜가 바뀌는 자정만 날짜를 적고 굵게 한다.
		const days = marks.filter(function (el) { return el.classList.contains("day"); });
		assert.equal(days.length, 1);
		assert.true(/^\d\d-\d\d 00:00$/.test(days[0].dataset.text));
		assert.true(marks.filter(function (el) { return el !== days[0]; }).every(function (el) { return /^\d\d:00$/.test(el.dataset.text); }));

		// 하루가 넘는 간격이면 날짜만 적는다.
		const month = chart({ interval_seconds: 21600, buckets: Array.from({ length: 120 }, function (_, i) { return { start: new Date(Date.parse("2026-11-24T00:00:00Z") + i * 6 * HOUR).toISOString(), count: 1 }; }) },
			"2026-11-24T03:10:06Z", "2026-12-23T23:10:06Z").$el.find(".histogram-ticks").children().get();
		assert.true(month.length >= 4 && month.length <= 7);
		assert.true(month.every(function (el) { return /^\d\d-\d\d$/.test(el.dataset.text) && el.classList.contains("day"); }));
	});

	QUnit.test("주소에 넣은 값이 그대로 돌아온다", function (assert) {
		const q = 'a="1 & 2 # + % \\ ? = \n 가" | limit 1';
		assert.equal(new URLSearchParams(link("search", { q: q }).split("?")[1]).get("q"), q);
	});
});
