import { expect, open, test } from "nsh/test";

// The test entries issue this code for every sign-in (TEST_CODE / DevCode).
const CODE = "424242";

async function signIn(email: string) {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", email);
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", CODE);
  await app.press("sign-in");
  await app.waitFor("who");
  return app;
}
async function add(app: Awaited<ReturnType<typeof signIn>>, title: string) {
  await app.type("title", title);
  await app.press("add");
  await app.waitFor("id:toggle:" + title);
}

test("back on Cloudflare (a new D1 database): the AWS changes are all there", async () => {
  const a = await signIn("a@example.com");
  await a.waitFor("id:toggle:检查迁回后的数据");
  const texts = a.texts();
  expect(texts).toContain("发布第一个 NSH 应用");
  expect(texts).toContain("☑");
  expect(texts).not.toContain("临时任务");
  expect(texts).not.toContain("仅 B 可见的采购单");

  const b = await signIn("b@example.com");
  await b.waitFor("id:toggle:仅 B 可见的采购单");
  expect(b.texts()).not.toContain("检查迁回后的数据");
});
