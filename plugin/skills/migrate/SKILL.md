---
name: migrate
description: Start moving an app off its PaaS onto a server with PaaSOut (analyze, plan, the person's approval, apply, verify, cutover).
argument-hint: "[app or spec file] [where it goes]"
disable-model-invocation: true
---

Move this app with PaaSOut: $ARGUMENTS

Follow the move-app-off-paas skill from this plugin, step by step. If no app was named, ask which
app (a platform app such as `do:shop` or `heroku:shop`, a spec file, or a repo directory) and
where it should go (a new server, `root@<address>`, or a server in `paasout servers list`).
Never ask for secret values and never approve a plan yourself.
