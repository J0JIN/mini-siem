$(function () {
	const $status = $("#health-status");

	$.ajax({ url: "/api/v1/health", dataType: "json", timeout: 5000 })
		.done(function () {
			$status.text("정상");
		})
		.fail(function (xhr) {
			// 503이면 API는 응답했고 일부 DB가 준비되지 않은 상태다.
			const components = xhr.responseJSON && xhr.responseJSON.components;
			if (!components) {
				$status.text(xhr.status === 0 ? "API 응답 없음" : "상태 확인 실패");
				return;
			}
			const down = Object.keys(components).filter(function (name) {
				return components[name] !== "ok";
			});
			$status.text("DB 준비 안 됨: " + down.join(", "));
		});
});
