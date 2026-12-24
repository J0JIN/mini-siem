// 값을 글자로, 값을 검색 조건으로 바꾼다. 요소를 만드는 함수는 값을 항상 텍스트로 넣는다.
(function () {
	const SEVERITIES = ["", "정보", "낮음", "보통", "높음", "치명"];

	// 서버의 internal/search가 받는 필드와 한도다.
	const FIELDS = ["id", "timestamp", "ingested_at", "source_type", "source", "host", "severity", "category", "action",
		"message", "src_ip", "dst_ip", "username", "process_name", "event_code", "tags"];
	const MAX_QUERY_BYTES = 4096;
	const MAX_PATH_DEPTH = 32;

	function pad(n, width) { return String(n).padStart(width || 2, "0"); }

	// 브라우저 시간대의 "2026-12-24 14:33:07.120". 해석할 수 없는 값은 그대로 둔다.
	function time(value) {
		const at = new Date(value);
		if (isNaN(at)) return String(value);
		return at.getFullYear() + "-" + pad(at.getMonth() + 1) + "-" + pad(at.getDate()) + " " +
			pad(at.getHours()) + ":" + pad(at.getMinutes()) + ":" + pad(at.getSeconds()) + "." + pad(at.getMilliseconds(), 3);
	}

	// 서머타임이 있는 시간대는 시각마다 차이가 다르다. 해석할 수 없는 값은 빈 문자열이다.
	function utcOffset(value) {
		const minutes = -new Date(value).getTimezoneOffset();
		if (isNaN(minutes)) return "";
		const size = Math.abs(minutes);
		return "UTC" + (minutes < 0 ? "-" : "+") + pad(Math.floor(size / 60)) + ":" + pad(size % 60);
	}

	function range(from, to) {
		return [from, to].map(function (at) { return time(at).replace(/\.000$/, ""); }).join(" ~ ");
	}

	function count(n) { return Number(n).toLocaleString("ko-KR"); }

	// 긴 값이 표를 느리게 하지 않게 자른다. 전체 값은 상세에서 보여 준다.
	function clip(text) {
		return text.length > 300 ? text.slice(0, 300).replace(/[\uD800-\uDBFF]$/, "") + "…" : text;
	}

	function severity(n) {
		return $("<span>").addClass("severity severity-" + Number(n)).text(n + " " + (SEVERITIES[n] || ""));
	}

	// error는 MiniSIEM.api가 거부한 값이다. retry를 주면 다시 시도 버튼을 붙인다.
	function errorBox(error, retry) {
		const $box = $("<div>").addClass("error-box").append(
			$("<strong>").text(error.title), $("<p>").text(error.message));
		if (retry) $box.append($("<button>").attr("type", "button").text("다시 시도").on("click", retry));
		if (error.requestId) $box.append($("<small>").text("요청 ID " + error.requestId));
		return $box;
	}

	function link(view, params) { return "#/" + view + "?" + new URLSearchParams(params); }

	// ---- JSON 원문 ----
	// 파싱하지 않고 토큰만 나눠, 수와 겹치는 키를 응답에 온 그대로 보여 준다. 입력은 유효한 JSON이어야 한다.
	const JSON_TOKEN = /"[^"\\]*(?:\\.[^"\\]*)*"|[{}[\],:]|[^\s{}[\],:"]+/g;

	function prettyJSON(text) {
		let out = "", depth = 0, previous = "";
		for (const [token] of text.matchAll(JSON_TOKEN)) {
			const opened = previous === "{" || previous === "[";
			const closes = token === "}" || token === "]";
			if (closes) depth--;
			if (closes ? !opened : opened || previous === ",") out += "\n" + "  ".repeat(depth);
			out += token === ":" ? ": " : token;
			if (token === "{" || token === "[") depth++;
			previous = token;
		}
		return out;
	}

	// 객체 원문을 [키, 값의 원문] 목록으로 나눈다.
	function jsonMembers(text) {
		const members = [];
		let depth = 0, key = null, start = 0;
		for (const match of text.matchAll(JSON_TOKEN)) {
			const token = match[0];
			if (depth === 1 && key === null && token[0] === '"') {
				key = JSON.parse(token);
			} else if (depth === 1 && token === ":") {
				start = match.index + 1;
			} else if (depth === 1 && key !== null && (token === "," || token === "}")) {
				members.push([key, text.slice(start, match.index).trim()]);
				key = null;
			}
			if (token === "{" || token === "[") depth++;
			else if (token === "}" || token === "]") depth--;
		}
		return members;
	}

	// ---- 검색 조건 ----

	// attributes의 경로에 쓸 수 있는 이름만 받는다. 서버의 validPath와 같다.
	function searchable(field) {
		if (!field.startsWith("attributes.")) return FIELDS.includes(field);
		const parts = field.slice("attributes.".length).split(".");
		return !parts[0].startsWith("__special_subcolumn") && parts.length <= MAX_PATH_DEPTH &&
			parts.every(function (part) { return /^[\p{L}\p{Nd}\p{M}_@-]+$/u.test(part); });
	}

	function tooLong(query) { return new TextEncoder().encode(query).length > MAX_QUERY_BYTES; }

	// field가 정확히 value인 조건이다. 빈 값은 값이 없다는 조건이 된다. 만들 수 없으면 null이다.
	function condition(field, value) {
		if (!searchable(field)) return null;
		const text = String(value ?? "");
		const bare = /^[\w.:@-]+$/.test(text) && !/^(and|or|not)$/i.test(text);
		const result = field + "=" + (bare ? text : '"' + text.replace(/["\\]/g, "\\$&") + '"');
		return tooLong(result) ? null : result;
	}

	// 검색식을 조건 부분과 | 뒤의 명령으로 나눈다. 따옴표 안의 공백과 |는 값이다.
	function splitQuery(query) {
		const terms = [];
		for (const match of query.matchAll(/\||(?:"[^"\\]*(?:\\[\s\S][^"\\]*)*"|[^\s"|])+/g)) {
			if (match[0] === "|") return { terms: terms, filter: query.slice(0, match.index).trimEnd(), commands: query.slice(match.index) };
			terms.push(match[0]);
		}
		return { terms: terms, filter: query.trimEnd(), commands: "" };
	}

	// 조건을 명령 앞에 더한다. 이미 있으면 그대로 두고, 검색식이 너무 길어지면 null이다.
	function addCondition(query, extra) {
		const { terms, filter, commands } = splitQuery(query);
		if (terms.includes(extra)) return query;
		const result = [filter, extra, commands].filter(Boolean).join(" ");
		return tooLong(result) ? null : result;
	}

	MiniSIEM.format = {
		time, utcOffset, range, count, clip, severity, errorBox, link,
		prettyJSON, jsonMembers, condition, splitQuery, addCondition,
	};
})();
