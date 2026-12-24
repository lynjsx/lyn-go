# Lyn-Go documentation: start here

This folder has one page per feature. If you are new to Lyn-Go, or new to web development in Go, read this page first: it tells you what to read in which order, and where to find the answer to "how do I ...?".

Three other documents complete the set:

- **[tutorial.md](tutorial.md)** builds a complete to-do app in eight steps: pages, state, forms, server functions, errors, tests, coverage and a deployable binary. **If you learn best by doing, start here.**
- **[USERGUIDE.md](../USERGUIDE.md)** is a tour of everything, with one small example per concept. Read it from the top when you start.
- **[glossary.md](glossary.md)** explains every term the docs use (island, RPC, overlay, SSE, migration, ...). Keep it open in a tab.

## How each page is organized

Most feature pages follow the same shape, so you know where to look:

1. **What it is and when to use it**: a few plain sentences.
2. **Quick start**: the smallest complete example that works. Copy it, run it, then change it.
3. **Use cases**: real tasks ("paginate a list", "send an email in the background"), each with complete code.
4. **Common mistakes**: the symptom you see, why it happens, and the fix.
5. **Reference**: every function and option, for when you know what you want.

Every snippet is meant to be copied. If one doesn't compile for you, that is a documentation bug: please report it.

## A learning path for your first week

You don't need to read everything. Follow these steps in order and stop when you have what your project needs.

**Day 1: run something.** The quickest way is [the tutorial](tutorial.md), which covers days 1–3 in one sitting. Or read:
1. [USERGUIDE §1](../USERGUIDE.md#1-zero-to-running-app-in-60-seconds): install the `lyn` command, create an app, and run `lyn serve`.
2. [USERGUIDE §2](../USERGUIDE.md#2-how-lyng-works-30-second-mental-model): the one idea behind `.lyng` files. A function that returns `lyn.Node` is UI; any other function is server code.

**Day 2: make the page interactive.**
3. [USERGUIDE §3.2–3.7](../USERGUIDE.md#32-click-counter-lynstate): state, inputs, lists and child components.
4. [browser-code.md](browser-code.md): which Go code can run in the browser, and what happens when you click.

**Day 3: talk to the server and a database.**
5. [USERGUIDE §5](../USERGUIDE.md#5-calling-go-server-functions-from-buttons-automatic-rpc): call a Go function from a button.
6. [db.md](db.md): tables, queries and migrations. [validate.md](validate.md): check user input.

**Day 4: users and pages.**
7. [USERGUIDE §4](../USERGUIDE.md#4-pages-routes-params-navigation--cookies): URLs, parameters and navigation.
8. [auth.md](auth.md): sign-up, login, protected pages.

**Day 5: make it solid.**
9. [lyntest.md](lyntest.md): write tests and measure coverage with `lyn test` and `lyn cover`.
10. [dev.md](dev.md): Studio, reading errors, and stepping through code with a debugger.

After that, pick features as you need them from the table below.

## "I want to ..."

| I want to ... | Read |
|---|---|
| Show a page at a URL | [USERGUIDE §4.1](../USERGUIDE.md#41-file-based-routing), [glossary: Page](glossary.md#page) |
| Update the screen when the user clicks or types | [USERGUIDE §3.2](../USERGUIDE.md#32-click-counter-lynstate), [browser-code.md](browser-code.md) |
| Show a list, filter it, or show something only sometimes | [USERGUIDE §3.5–3.6](../USERGUIDE.md#35-conditional-rendering---and-lynif), [ui.md](ui.md) for ready-made tables and pagination |
| Add a ready-made table, pager, dialog, 10,000-row list or CRUD panel | [ui-kit.md](ui-kit.md) |
| Build components: forms, lists, child components, dialogs, uploads, drag and drop | [components.md](components.md) |
| Share state between two components (e.g. a cart badge) | [USERGUIDE §3.9](../USERGUIDE.md#39-shared-cross-component-state-lyncontext) |
| Run Go code on the server when a button is clicked | [USERGUIDE §5](../USERGUIDE.md#5-calling-go-server-functions-from-buttons-automatic-rpc) |
| Build a JSON API or a file download | [USERGUIDE §6](../USERGUIDE.md#6-rest-json-file-uploads--custom-downloads) |
| Use Lyn in an app that has a router already (chi, Gin, Echo), or in a folder of a site | [host-app.md](host-app.md) |
| Accept file uploads and store them | [storage.md](storage.md), [USERGUIDE §6.4](../USERGUIDE.md#64-multipart-file-uploads-lynuploadedfile) |
| Store and query data in SQLite, Postgres or MySQL | [db.md](db.md) |
| Check form input and show errors | [validate.md](validate.md) |
| Read settings and secrets from `.env` | [config.md](config.md) |
| Add login, roles, granular permissions, OAuth (GitHub/Google) or API tokens | [auth.md](auth.md), [admin.md](admin.md) |
| Build an Application Admin Console (`/_lyn/admin`), CSV import/export, and Roles/User Groups RBAC | [admin.md](admin.md) |
| Make a slow page fast by remembering results | [cache.md](cache.md) |
| Send emails | [mail.md](mail.md) |
| Notify users by email, in-app or webhook | [notify.md](notify.md) |
| Do slow work in the background | [queue.md](queue.md) |
| Run something every night or every hour | [schedule.md](schedule.md) |
| Run a multi-step process that survives restarts | [workflow.md](workflow.md) |
| Update the page when data changes on the server | [live.md](live.md) |
| Push messages to browsers (chat, live feed) | [broadcast.md](broadcast.md), [live.md](live.md) |
| React to things happening inside the app ("order placed") | [events.md](events.md) |
| See where a slow request spends its time | [trace.md](trace.md), [dev.md](dev.md) (Studio) |
| Split part of the app into its own service | [service.md](service.md) (most apps don't need this) |
| Write tests and measure coverage | [lyntest.md](lyntest.md) |
| Debug a panic or step through code | [dev.md](dev.md#debugging-server-code) |
| Get errors and autocomplete in my editor | [lsp.md](lsp.md) |

## All pages

**Building the UI:** [components.md](components.md) (components, state, forms, lists, `lyn.Call`) · [browser-code.md](browser-code.md) (what runs in the browser) · [ui.md](ui.md) (ready-made components, z-index layers) · [ui-kit.md](ui-kit.md) (UI Kit components, one by one) · [live.md](live.md) (auto-updating data)

**Your project:** [project-structure.md](project-structure.md) (the layout and `lyn.json` keys every Lyn port shares, what `lyn new` writes, upgrading)

**Server and data:** [db.md](db.md) · [validate.md](validate.md) · [config.md](config.md) · [cache.md](cache.md) · [storage.md](storage.md)

**Users, admin and messages:** [auth.md](auth.md) · [admin.md](admin.md) (Application Admin Console `/_lyn/admin` & Granular RBAC) · [mail.md](mail.md) · [notify.md](notify.md)

**Background and realtime:** [queue.md](queue.md) · [schedule.md](schedule.md) · [workflow.md](workflow.md) · [events.md](events.md) · [broadcast.md](broadcast.md)

**Running, testing and debugging:** [lyntest.md](lyntest.md) · [dev.md](dev.md) · [lsp.md](lsp.md) · [trace.md](trace.md) · [service.md](service.md) · [host-app.md](host-app.md)

## When you're stuck

1. Run `lyn check`. It finds most `.lyng` mistakes and often suggests the fix ("Did you mean ...?").
2. Read the error's file and line. Errors, panics and stack traces point at your `.lyng` file and line ([why](glossary.md#line-directive)).
3. Check the page's **Common mistakes** section, then [USERGUIDE §10](../USERGUIDE.md#10-common-mistakes--quick-fixes).
4. Open Studio at `/_lyn/studio` while `lyn serve` runs, to see requests, SQL and errors ([dev.md](dev.md)).
5. Look at a working app: `examples/site` (small), `examples/bank` and `examples/coop` (larger, with tests).
