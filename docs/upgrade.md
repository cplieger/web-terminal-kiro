# From Web Terminal for Kiro to Sénéchal for Kiro

This page is for readers who run version 5 of Web Terminal for Kiro and want Sénéchal for Kiro. It is the same app under its new name, with a sign-in and with settings on the page. Set aside a quarter of an hour. Your projects, kiro-cli's sign-in and your conversations stay where they are.

## What is new

- The app is called Sénéchal for Kiro. The image, the container in the examples and the command in it are called `senechal-kiro`, and its numbers begin again at 1.
- The page asks who you are. The first start makes your account, with a password and an authenticator app or a passkey.
- Settings are on the page. The environment variables of version 5 do nothing any more.
- The address begins with `https://`. The server makes a certificate itself, or takes yours.
- The account, the settings and the open tabs lie in a new folder, `/data`, and are backed up every night.
- Scripts and monitoring use API keys and a port of their own.

## Before you begin

1. Write down the values you have under `environment:`. You enter them on the page later.
2. Stop the container, and copy the `config` folder. With that copy and your old `compose.yaml` you can go back.
3. Open tabs do not come back this once. Their conversations are kept: type `/sessions` in a new tab to go on with one.

## The steps

1. Add a folder for `/data` to your `compose.yaml`. Without it the server does not start.

   ```yaml
       volumes:
         - "/opt/appdata/web-terminal-kiro/data:/data"
         - "/opt/appdata/web-terminal-kiro/config:/config"
         - "/opt/appdata/web-terminal-kiro/workspace:/workspace"
         - "/opt/appdata/web-terminal-kiro/uploads:/uploads"
   ```

   With a `user:` line, give the folder to that user first, such as with `sudo chown 1000:1000 /opt/appdata/web-terminal-kiro/data`.
2. Set the image to `ghcr.io/escarcelle/senechal-kiro:dev`, and delete the variables of the table below. Call the service and the container `senechal-kiro` too, because the pages name it so in each command. Your folders can keep their names.
3. If you have the sandbox turned on, load the [two security profiles](sandbox.md) again. The one for AppArmor is called `senechal-kiro-sandbox` now, also under `security_opt`.
4. Run `docker compose up -d --remove-orphans`, which takes the old container away, and open `https://<server address>:9848`. Your browser warns about the certificate. [Your own certificate](configuration.md#your-own-certificate) says what you can do about it.
5. Make your account.
6. Open the settings, and enter what you wrote down. Then confirm them. No tab starts before that, because the server cannot know whether you had the sandbox turned on.

## Where each setting is now

| In version 5 | Now |
| --- | --- |
| `WORK_DIR` | Kiro, **Folder** |
| `KIRO_CLI_CHAT_ARGS` | Kiro, **Flags** |
| `KIRO_CLI_HIGH_THROUGHPUT` | Kiro, **Faster start for many tabs** |
| `KIRO_CLI_SANDBOX` | Kiro, **Run Kiro's commands in a sandbox** |
| `MAX_SESSIONS` | Tabs, **Open at once** |
| `SCROLLBACK` | Tabs, **Lines of history** |
| `GH_TOKEN_FILE`, `GITHUB_TOKEN_FILE` | Tools, **GitHub token** |
| `GH_TOKEN`, `GITHUB_TOKEN` | Tools, **GitHub token**. The programs in your tabs still see the variable, so keep it if they need it |
| `TOOL_CATALOG_REFRESH` | Tools, **Look for a new list every** |
| `TOOL_CATALOG_URL` | Tools, **Address of the tool list** |
| `ALLOWED_HOSTS` | The names under [Address](configuration.md#address). The server's number needs no entry |
| `TRUSTED_PROXIES` | The [trusted proxies](configuration.md#behind-a-reverse-proxy) |
| `LOG_LEVEL` | Log, **What the log holds** |
| `TOOL_CATALOG_PATH`, `BUNDLED_TOOLS_PATH` | Gone. The image has both files at a fixed place |

`LISTEN_ADDR` stays a variable, and names the HTTPS port now.

## Your reverse proxy

A proxy that spoke to port `9848` without encryption gets an answer no more. Point it at port `9849`, and add its address to the trusted proxies. If it asked for a login of its own, you can take that away: the app has one now. [Behind a reverse proxy](configuration.md#behind-a-reverse-proxy) has the steps.

## Monitoring and scripts

- `/healthz` moved to port `9850`, with the same answer. Publish that port if something outside the host asks for it.
- A script needs an [API key](configuration.md#api-keys). The calls have new addresses, which your server describes at `/api/reference`: `/api/terminals` in place of `/api/sessions`, and `/api/terminals/{id}/open` in place of `/ws?session=<id>`.
- Kiro in a tab needs a key too when it is to call the server.
- Each line of the log has a fixed name, such as `sandbox.check.failed`, in place of a sentence. If you search the log or alert on it, take the name from [Log lines](logs.md).

## Going back

1. Stop the container.
2. Put your old `compose.yaml` back, and start it again.

Sénéchal for Kiro changes nothing in `/config` that version 5 cannot read, so the copy is only for the case that something goes wrong. The tabs you had open in version 5 come back as they were. The `/data` folder can stay for your next try.
