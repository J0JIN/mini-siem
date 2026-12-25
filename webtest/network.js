// 네트워크만 대신하고 응답 해석은 실제 jQuery에 맡긴다. 화면 파일보다 먼저 불러온다.
window.network = (function () {
	const requests = [];

	$.ajaxTransport("json", function (options) {
		const request = { name: options.type + " " + options.url, body: options.data && JSON.parse(options.data), aborted: false };
		return {
			send: function (headers, complete) {
				// status가 0이면 연결 끊김이다.
				request.reply = async function (status, body, responseHeaders) {
					const text = typeof body === "string" ? body : JSON.stringify(body);
					complete(status, status ? "" : "error", { text: text }, responseHeaders);
					await new Promise(function (resolve) { setTimeout(resolve); }); // 화면이 Promise로 받은 결과를 그린 뒤
				};
				// jQuery가 제한 시간을 넘겼을 때와 같은 결과다.
				request.expire = async function () {
					complete(0, "timeout");
					await new Promise(function (resolve) { setTimeout(resolve); });
				};
				requests.push(request);
			},
			abort: function () { request.aborted = true; },
		};
	});

	return {
		// 아직 꺼내지 않은 요청 하나를 보낸 순서대로 꺼낸다.
		take: function () {
			if (!requests.length) throw new Error("보낸 요청이 없음");
			return requests.shift();
		},
		count: function () { return requests.length; },
	};
})();

// 주기적인 갱신은 시험이 tick을 부를 때만 일어난다.
window.timers = new Map();
window.setInterval = function (run, ms) {
	const id = Math.max(0, ...timers.keys()) + 1;
	timers.set(id, { run: run, ms: ms });
	return id;
};
window.clearInterval = function (id) { timers.delete(id); };
window.tick = function () { for (const timer of [...timers.values()]) timer.run(); };

// 다음 주소 변경을 화면이 처리할 때까지 기다린다. app.js가 먼저 등록하므로 화면이 바뀐 뒤에 끝난다.
window.hashChanged = function () {
	return new Promise(function (resolve) { window.addEventListener("hashchange", resolve, { once: true }); });
};

window.visit = async function (hash) {
	if (location.hash === hash) return;
	const changed = hashChanged();
	location.hash = hash;
	await changed;
};
