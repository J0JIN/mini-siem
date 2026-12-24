const { defineConfig } = require("@playwright/test");

const ci = !!process.env.CI;

module.exports = defineConfig({
	forbidOnly: ci,
	use: {
		baseURL: process.env.MINISIEM_URL || "http://127.0.0.1:8080",
		// CI는 버전이 고정된 Chromium을 받고, 로컬은 설치된 Chrome을 쓴다.
		channel: ci ? undefined : "chrome",
	},
});
