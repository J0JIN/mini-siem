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

	QUnit.test("주소에 넣은 값이 그대로 돌아온다", function (assert) {
		const q = 'a="1 & 2 # + % \\ ? = \n 가" | limit 1';
		assert.equal(new URLSearchParams(link("search", { q: q }).split("?")[1]).get("q"), q);
	});
});
