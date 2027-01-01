---
title: Secrets
nav_order: 8
description: Let plugins use keys and tokens without showing them to the model.
---

# Secrets

A plugin that talks to a service often needs a key or a token. Keep these in
`secrets.json` in igor's home folder, where no plugin and no tool of the model can
read them. Do not put them in the workspace, and do not type them in a chat.

```bash
cp secrets.example.json igor-home/secrets.json
```

```bash
chmod 600 igor-home/secrets.json
```

```json
{
  "github": {
    "description": "GitHub token that can read issues",
    "env": "GITHUB_TOKEN",
    "hosts": ["api.github.com"]
  }
}
```

## Settings

The name may have letters, digits and `_`. For each secret:

| Setting | Meaning |
|---|---|
| `description` | What it is for. You and the model see this. Name the service: if there is a [library](libraries.md#using-one) for it, the model is then told to use that. |
| `value` | The secret itself, at least 8 characters. |
| `env` | In place of `value`: the environment variable that holds it. Set it for `igor-server` too. |
| `hosts` | Optional. The hosts it may be sent to, such as `api.github.com`. A name alone means the usual port, 443 for `https` and 80 for `http`. For another, add it: `api.example.com:8443`, or `[::1]:8080` for an IPv6 address. Then only that port is allowed. `*.example.com` stands for [every host under that name](#all-hosts-under-a-name). Left out or empty, the secret may be sent to **any host**. |
| `query` | Only for a service that wants its key in the address: the name of the query parameter, such as `appid`. It needs `hosts` as well. |
| `address` | Set to `true` if the value is a whole web address, such as that of a webhook, which anyone who has it can use. See [below](#a-secret-that-is-a-whole-address). |
| `send` | Set to `false` for a key that should never leave this computer, such as one for decoding a file. A plugin can still get it with `secret()`, but igor refuses any request that contains it, to any host. Not together with `hosts` or `query`. |

igor does not start if there is a mistake in the file, or if the file is inside the
workspace. It warns you if other users of the computer can read it. A change to the
file counts at once, for `igor-server` too, but a chat that is open tells its model
about new secrets only once you open it again. Without the file there are no secrets,
and nothing is different.

### All hosts under a name

Some services answer from hosts that you cannot know beforehand, such as
`us-east1-b.gateway.example.com`. For those, begin an entry of `hosts` with `*.`:

```json
"hosts": ["api.example.com", "*.gateway.example.com"]
```

- It stands for every host whose name ends in `.gateway.example.com`, however many parts are in
  front. It does not stand for `gateway.example.com` itself. List that too if you need it.
- The port works as for any other host: `*.gateway.example.com:8443` allows only 8443.
- The `*` can only be at the beginning, for whole parts of the name, and at least two parts have
  to follow it. `*.com` is a mistake.

Use it only for a name that belongs to the service alone. Where anyone can get a host under a name,
as with `*.github.io` or `*.co.uk`, it would let the secret go to strangers, and igor cannot tell.
Name the hosts one by one wherever you know them.

## Using a secret in a plugin

Usually you just ask igor for the plugin. The model is
told the names, descriptions and hosts of your secrets, never the values, and writes:

```basic
function run(args)
    let headers = {"Authorization": "Bearer " + secret("github")}
    let reply = http_request("GET", "https://api.github.com/issues", "", headers)
    return len(json_parse(reply["body"]))
endfunction
```

For a secret with `query`, the plugin gives its name as the fifth argument, and igor
adds it to the address. The script never holds the value:

```basic
let reply = http_request("GET", "https://api.weather.example/now?city=Oslo", "", {}, "weather")
```

### In a websocket

The plugin of a thread can send a secret on a [connection](threads.md#staying-connected-to-a-service)
that it keeps open, in the headers with which it opens it or in a message:

```basic
let ws = ws_open("wss://gateway.example.com", {"Authorization": "Bearer " + secret("gateway")})
ws_send(ws, json_stringify({"op": "identify", "token": secret("gateway")}))
```

Each message is checked like a request, against the host that the connection was opened to. So
`hosts` has to name that host, which is often another than the one for ordinary requests, such as
`gateway.example.com` beside `api.example.com`. For `wss` the usual port is 443. If the
service sends you on to a host of its choice, allow
[all hosts under its name](#all-hosts-under-a-name).

A secret with `query` or `address` cannot be used for the address of a websocket.

### A secret that is a whole address

Some services, such as Discord and Slack, give you an address to send to, and no key.
Whoever has the address can use it, so all of it is the secret:

```json
{
  "discord_alerts": {
    "description": "Webhook of my alerts channel in Discord",
    "value": "https://discord.com/api/webhooks/...",
    "address": true
  }
}
```

The plugin leaves the address of its request empty and gives the name as the fifth
argument. igor sends the request there, and the script never holds the address:

```basic
let reply = http_request("POST", "", body, {"Content-Type": "application/json"}, "discord_alerts")
```

`secret("discord_alerts")` is refused. The value has to begin with `https://`. Plain
`http://` works only for a private address, and only if `http.allow_private` is on. It
says itself where it goes, so it cannot have `hosts`, `query` or `"send": false`. A
redirect to another host is not followed. You and the model are shown the host, and
nothing after it.

See [Notifications](notifications.md) for complete plugins that use one.

### The name

The name has to be written out in quotes, in the plugin or in a script it imports, so
that igor can tell which secrets a plugin uses by reading it. Any other name is
refused when the plugin runs. A plugin can also pass the name, in quotes, to a function of
a [library](libraries.md#passing-the-name-of-a-secret) whose manifest says that the
argument is one. A secret can only be used while `run` is running, not in
`manifest()` or outside the functions.

## What protects a secret

The value of a secret is handed to code that the model wrote, so there
are four things around it:

1. **You approve the plugin.** Before a plugin that uses a secret runs for the first
   time, igor asks you. It names the secrets and their hosts. Answer `yes` to approve,
   `show` to see the code first, and anything else to refuse. The answer counts for
   exactly this code: if the plugin, a script it imports or the manifest of that is
   changed, you are asked again, and `show` begins with what is different.
2. **It goes only to its hosts,** if you list them. A request with the value in its
   address, headers or body is not sent to a host or port that is not on the list,
   nor is a redirect to one followed. The same goes for a message on a websocket. Without a list it may go to any host, the
   question to you says so, and your approval is all that decides where it goes. With
   or without a list, the address has to be `https` or `wss`, except for a private address if
   `http.allow_private` is on.
3. **A check of the code.** When a plugin is written, igor looks for places where the
   value, or something worked out from it such as its length, could be read: a
   `print` or a `return`, for example. The model is told, and the question to you has a
   warning.
4. **Blanking.** Wherever text leaves a plugin, the value is replaced with
   `[secret github]`: in its result, what it prints, its errors and its log. Chats,
   session logs and the records of tasks are made from that. The summary of a scheduled
   plugin is made from the same, and is itself blanked too. `file_write` and
   `file_append` refuse text with a secret in it.

## When there is nobody to ask

With `-p`, in a background task or in a scheduled
run, the plugin does not run. The error says why, and the plugin is in your inbox until
you decide. Press Enter on it in the Inbox view, or use:

```bash
bin/igor -approve <plugin>
```

This runs nothing. If you schedule a plugin that uses a secret, igor asks about the
secret then, and the question about the schedule names it as well. The same goes for the
[notification plugin](notifications.md) that its results are sent through.

With `"secret_use"` in `tasks.auto_approve`, plugins may use secrets without asking
you, and the inbox tells you which did. That gives up the first protection. A plugin
with a warning from the check is never approved in this way.

Approvals are kept in `tasks/secret-uses.json` in the home folder. To take one back,
delete its entry there.

## What this does not do

- A secret with no `hosts` can be sent anywhere by a plugin you approved, and a
  redirect can take it to another host. List the hosts wherever you know them, and
  give a key that is never meant to be sent `"send": false`.
- Plugins have no functions for decrypting or hashing yet, so a key for decoding is
  only of use to a script that does the decoding itself.
- A plugin you approved can still misuse a key on the key's own hosts, for example to
  delete something. Give igor keys that can do no more than they need to.
- Blanking and the host check look for the exact text, and for it in base64,
  URL-encoded and as written in JSON. A script that reverses the value or takes it
  apart gets past both, and may get past the check of the code. Your approval is what
  guards against that, so look at the code.
- Of a secret that is a whole address, igor also looks for its parts, if they are at
  least 16 characters long and not just a number. A shorter one, sent alone, is not found.
- Only the secret itself is protected, not what a service answers. What a plugin
  fetches or decrypts with a key can be read by the model like anything else. With a
  summary on a schedule, it is sent to the model on every run, on the server of the
  profile you chose for it. The question that asks you to approve such a schedule says
  so in a line marked NOTE.
- A secret that you type in a chat yourself is sent to the model and saved.
