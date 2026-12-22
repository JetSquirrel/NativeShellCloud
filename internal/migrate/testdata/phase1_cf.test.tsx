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

test("on Cloudflare: A and B each write their own todos", async () => {
  const a = await signIn("a@example.com");
  await add(a, "发布第一个 NSH 应用");
  await add(a, "临时任务");
  const b = await signIn("b@example.com");
  await b.waitUntil(() => b.texts().includes("还没有待办"));
  await add(b, "仅 B 可见的采购单");
});
