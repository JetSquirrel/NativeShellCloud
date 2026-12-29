import { List, mount, signal, Text, View } from "nsh";
import { Button, Input } from "nsh/base";
import { auth, CloudError, db, type Todos, type User } from "./generated/cloud";

const MESSAGES: Record<string, string> = {
  network: "网络不可用，请稍后重试",
  invalid_code: "验证码不正确或已过期",
  link_required: "这个邮箱还没有获准使用",
  not_member: "这个邮箱还没有获准使用",
  unauthenticated: "登录已过期，请重新登录",
  frozen: "正在迁移，暂时只能查看",
  moved: "应用已迁到新地址，请更新后再试",
  quota_exceeded: "已超出用量上限，请联系应用管理员",
  rate_limited: "请求验证码太频繁，请一小时后再试",
  mail_not_configured: "服务端还没有配置发信",
};

function message(e: unknown): string {
  if (e instanceof CloudError) return MESSAGES[e.code] ?? e.message;
  return e instanceof Error ? e.message : String(e);
}

function App() {
  // undefined: still reading the session kept on this device
  const user = signal<User | null | undefined>(undefined);
  const todos = signal<Todos[]>([]);
  // False until the first list has arrived: an empty list is not yet "no todos".
  const loaded = signal(false);
  const error = signal("");
  const busy = signal(false);
  const email = signal("");
  const code = signal("");
  const codeSent = signal(false);
  const title = signal("");

  async function run(fn: () => Promise<void>) {
    if (busy()) return;
    busy.set(true);
    error.set("");
    try {
      await fn();
    } catch (e) {
      error.set(message(e));
      if (e instanceof CloudError && e.code === "unauthenticated") user.set(null);
    } finally {
      busy.set(false);
    }
  }

  // Every page, because the server lists the oldest first; shown newest first,
  // so a todo just added is in sight.
  const reload = async () => {
    const all: Todos[] = [];
    let after: string | undefined;
    do {
      const page = await db.todos.page({ limit: 500, after });
      all.push(...page.items);
      after = page.next ?? undefined;
    } while (after);
    todos.set(all.reverse());
    loaded.set(true);
  };

  run(async () => {
    const u = await auth.currentUser();
    user.set(u);
    if (u) await reload();
  });

  const sendCode = () =>
    run(async () => {
      await auth.start(email());
      codeSent.set(true);
    });
  const signIn = () =>
    run(async () => {
      user.set(await auth.verify(email(), code()));
      code.set("");
      codeSent.set(false);
      await reload();
    });
  const signOut = () =>
    run(async () => {
      await auth.signOut();
      todos.set([]);
      loaded.set(false);
      user.set(null);
    });
  const add = () =>
    run(async () => {
      await db.todos.create({ title: title() });
      title.set("");
      await reload();
    });
  const toggle = (t: Todos) =>
    run(async () => {
      await db.todos.update(t.id, { done: !t.done });
      await reload();
    });
  const remove = (t: Todos) =>
    run(async () => {
      await db.todos.delete(t.id);
      await reload();
    });

  const field = "h-11 rounded-(--radius) border border-border bg-background px-3 text-base text-foreground";
  const primary = "h-11 items-center justify-center rounded-(--radius) bg-primary px-4 active:bg-primary/90 disabled:opacity-50";

  return (
    <View class="flex-1 gap-4 bg-background px-4 pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)]">
      <Text class="pt-4 text-2xl font-semibold text-foreground">待办</Text>
      {error() ? <Text testID="error" class="text-sm text-destructive">{error()}</Text> : null}
      {user() === undefined ? (
        <Text class="text-muted-foreground">加载中…</Text>
      ) : user() === null ? (
        <View class="gap-3">
          <Input testID="email" class={field} placeholder="邮箱" keyboardType="email-address" autoCapitalize="none" autoCorrect={false} value={email()} onChange={(e) => email.set(e.value)} />
          {codeSent() ? (
            <View class="gap-3">
              <Text class="text-sm text-muted-foreground">如果这个邮箱已获准，验证码已发到邮箱，10 分钟内有效。</Text>
              <Input testID="code" class={field} placeholder="6 位验证码" keyboardType="number-pad" maxLength={6} value={code()} onChange={(e) => code.set(e.value)} onSubmit={signIn} />
              <Button testID="sign-in" class={primary} disabled={busy()} onPress={signIn}>
                <Text class="text-primary-foreground">登录</Text>
              </Button>
            </View>
          ) : (
            <Button testID="send-code" class={primary} disabled={busy()} onPress={sendCode}>
              <Text class="text-primary-foreground">发送验证码</Text>
            </Button>
          )}
        </View>
      ) : (
        <View class="flex-1 gap-3">
          <View class="flex-row items-center justify-between">
            <Text testID="who" class="text-sm text-muted-foreground">{user()?.email}</Text>
            <Button testID="sign-out" onPress={signOut}>
              <Text class="text-sm text-primary">退出</Text>
            </Button>
          </View>
          <View class="flex-row gap-2">
            <Input testID="title" class={field + " flex-1"} placeholder="要做什么？" value={title()} onChange={(e) => title.set(e.value)} onSubmit={add} />
            <Button testID="add" class={primary} disabled={busy()} onPress={add}>
              <Text class="text-primary-foreground">添加</Text>
            </Button>
          </View>
          {!loaded() && busy() ? <Text testID="loading" class="text-muted-foreground">正在加载…</Text> : null}
          {loaded() && todos().length === 0 ? <Text class="text-muted-foreground">还没有待办</Text> : null}
          <List testID="todos" class="flex-1" each={todos()} keyExtractor={(t) => t.id}>
            {(t) => (
              <View class="flex-row items-center gap-3 py-2">
                <Button testID={"toggle:" + t().title} role="checkbox" onPress={() => toggle(t())}>
                  <Text class="text-lg text-foreground">{t().done ? "☑" : "☐"}</Text>
                </Button>
                <Text class={"flex-1 text-base " + (t().done ? "text-muted-foreground line-through" : "text-foreground")}>{t().title}</Text>
                <Button testID={"delete:" + t().title} onPress={() => remove(t())}>
                  <Text class="text-sm text-destructive">删除</Text>
                </Button>
              </View>
            )}
          </List>
        </View>
      )}
    </View>
  );
}

mount(App);
