import { expect, open, test } from "nsh/test";

test("the old Cloudflare end after the switch: it lets nobody in and says where the app went", async () => {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", "a@example.com");
  await app.press("send-code");
  await app.waitFor("error");
  expect(app.texts()).toContain("应用已迁到新地址，请更新后再试");
  expect(app.texts()).not.toContain("临时任务");
});
