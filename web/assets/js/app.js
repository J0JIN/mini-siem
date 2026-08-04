$(function () {
	$.getJSON("/api/v1/health")
		.done(function (data) {
			$("#health-status").text("ok: " + data.status);
		})
		.fail(function () {
			$("#health-status").text("unreachable");
		});
});
