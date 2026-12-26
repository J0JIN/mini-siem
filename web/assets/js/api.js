// 모든 HTTP 호출과 공통 오류를 맡는다. 화면은 MiniSIEM.api만 쓴다.
window.MiniSIEM = { views: {} };

(function () {
	const MINUTE = 60 * 1000;

	// 서버 시계 - 브라우저 시계(ms). 브라우저의 시계는 틀릴 수 있어 응답의 Date 헤더로 잰다.
	let skew = 0;

	// 서버는 요청을 받은 뒤 10초 안에 응답을 끝낸다. 이보다 길면 응답이 오지 않는 것이다.
	const TIMEOUT_MS = 15000;

	const TITLES = {
		400: "요청을 처리할 수 없음",
		401: "로그인이 필요함",
		403: "허용하지 않는 요청",
		404: "찾을 수 없음",
		409: "지금은 처리할 수 없음",
		422: "처리할 수 없는 결과",
		429: "요청이 몰림",
		503: "서버가 처리하지 못함",
	};

	// 화면이 받는 오류는 title, message, status, code, details, requestId, unsure를 항상 갖는다. body는 응답의 원래 JSON이다. 429에는 retryAfter도 있다.
	function toError(xhr, reason) {
		const body = xhr.responseJSON || {};
		const error = {
			status: xhr.status,
			code: body.code || reason,
			title: TITLES[xhr.status] || "오류 (HTTP " + xhr.status + ")",
			message: body.message,
			details: body.details || {},
			requestId: body.request_id || "",
			unsure: !(xhr.status >= 400 && xhr.status < 500), // 바꾸는 요청이었다면 반영됐을 수 있다.
			body: body,
		};
		if (reason === "timeout") {
			error.title = "응답 시간 초과";
			error.message = "기다렸지만 응답이 오지 않았습니다. 잠시 뒤 다시 시도하고, 반복되면 API와 DB의 상태를 확인하세요.";
		} else if (xhr.status === 0) {
			error.title = "연결 끊김";
			error.message = "API에 연결하지 못했거나 응답이 중간에 끊겼습니다. API가 켜져 있는지 확인하고 다시 시도하세요.";
		} else if (!error.message) {
			error.message = "API의 응답을 해석하지 못했습니다. 주소와 API 로그를 확인하세요.";
		} else if (xhr.status === 429) {
			error.retryAfter = Number(xhr.getResponseHeader("Retry-After")) || 1; // 초
			error.message = (error.code === "too_many_attempts" ? "로그인에 여러 번 실패했습니다. " : "처리 중인 요청이 많습니다. ") + error.retryAfter + "초 뒤에 다시 시도하세요.";
		}
		return error;
	}

	// signal은 AbortSignal이다. 취소한 요청도 거부되므로 호출한 쪽은 signal.aborted이면 결과를 버린다.
	function send(method, path, options) {
		const { body, signal, timeout } = options || {};
		const { login } = MiniSIEM;
		// 앞 사용자의 입력을 지금 쿠키의 사용자로 보내지 않는다. 페이지를 새로 불러오는 중이라 결과를 받을 화면도 없다.
		if (login.left()) return new Promise(function () {});
		const logins = login.count();
		return new Promise(function (resolve, reject) {
			const xhr = $.ajax({
				url: "/api/v1" + path,
				method: method,
				dataType: "json",
				contentType: "application/json",
				data: body && JSON.stringify(body),
				timeout: timeout || TIMEOUT_MS,
			});
			xhr.then(function (data) {
				if (login.left()) return;
				const date = Date.parse(xhr.getResponseHeader("Date")); // 초 단위로 버린 값이다.
				if (!isNaN(date)) skew = date + 1000 - Date.now();
				resolve({ data: data, text: xhr.responseText, at: date || Date.now() });
			},
				function (failed, reason) {
					if (login.left()) return;
					const error = toError(xhr, reason);
					// 다시 로그인하기 전에 보낸 요청이 늦게 실패한 것이면 묻지 않는다.
					if (error.code === "unauthenticated" && login.count() === logins) login.ask();
					reject(error);
				});
			if (!signal) return;
			if (signal.aborted) xhr.abort();
			signal.addEventListener("abort", function () { xhr.abort(); }, { once: true });
		});
	}

	async function request(method, path, options) {
		return (await send(method, path, options)).data;
	}

	// 최근 span(ms)의 요약. at은 응답한 서버의 시각이다.
	async function summary(span, signal) {
		const used = skew;
		const to = Math.ceil((Date.now() + used) / MINUTE) * MINUTE; // 서버도 분에 맞춘다. 먼저 맞춰야 30일을 넘지 않는다.
		const params = new URLSearchParams({ from: new Date(to - span).toISOString(), to: new Date(to).toISOString() });
		const { data, at } = await send("GET", "/dashboard/summary?" + params, { signal: signal });
		// 시계가 크게 틀린 것을 이제 알았으면 엉뚱한 구간을 읽은 것이다.
		if (Math.abs(skew - used) > MINUTE) return summary(span, signal);
		return { data: data, at: at };
	}

	MiniSIEM.api = {
		request: request,

		health: function () { return request("GET", "/health", { timeout: 5000 }); },

		now: function () { return Date.now() + skew; }, // 서버의 시각

		summary: summary,

		search: function (body, signal) { return request("POST", "/events/search", { body: body, signal: signal }); },

		// 검색 응답을 { data, text }로 돌려준다. text는 아래와 같은 이유로 쓰는 원문이다.
		searchText: function (body, signal) { return send("POST", "/events/search", { body: body, signal: signal }); },

		// 이벤트의 응답 원문을 돌려준다. JSON.parse를 거치면 2^53을 넘는 수와 이름이 겹치는 키가 달라진다.
		// timestamp가 없으면 보관 기간 전체에서 찾으므로 항상 넘긴다.
		eventText: async function (id, timestamp, signal) {
			const path = "/events/" + encodeURIComponent(id) + "?timestamp=" + encodeURIComponent(timestamp);
			return (await send("GET", path, { signal: signal })).text;
		},
	};
})();
