# 东京 TK：cmdcs.ai HTTPS 与自动续期

此目录保存已部署的证书运维脚本、最小权限 IAM 模板和操作说明。目录名按项目约定保留为 `certifcate`。Git 提交或拉取本身不会更新服务器配置。

## 文件与部署位置

| 项目 | 位置或值 |
| --- | --- |
| 证书部署脚本 | [`tk-register-deploy-cert`](tk-register-deploy-cert) |
| IAM 权限模板 | [`iam-policy.template.json`](iam-policy.template.json) |
| 站点 | `https://cmdcs.ai/tk-register/` |
| 东京部署目录 | `/home/ubuntu/Code/tk_register` |
| Certbot 证书名称 | `cmdcs.ai` |
| 正式证书来源 | `/etc/letsencrypt/live/cmdcs.ai/` |
| TK 宿主机证书目录 | `/home/ubuntu/Code/tk_register/tls` |
| 容器证书目录 | `/etc/tk-register/tls`，只读目录挂载 |
| 容器名称 | `tk-register` |
| 已安装脚本 | `/usr/local/sbin/tk-register-deploy-cert` |
| Certbot 部署 hook | `/etc/letsencrypt/renewal-hooks/deploy/tk-register-cmdcs-ai`，指向上述脚本 |
| 最近一次部署结果 | `/var/lib/tk-register-certbot/deploy-status.json` |
| 脚本自动备份 | `/var/lib/tk-register-certbot/backups/` |
| 配置切换前的人工备份 | `/root/tk-register-https-backups/` |
| 自动续期定时器 | `certbot.timer` |

脚本固定服务于该域名和目录。迁移到其他服务器或域名时，先核对并调整脚本常量、IAM 模板、容器名称、证书目录和本机 HTTPS 端口，再进行演练。

**禁止提交 `.env`、证书、私钥、AWS 凭据、Certbot 账户数据、日志、状态文件和任何备份。** 本目录的 `.gitignore` 只放行上表中的两个源文件、本说明和忽略规则；不要使用 `git add -f` 绕过它。

## 前置条件和备份

本方案维护已经运行的东京 TK。容器内 Nginx 以 root 启动，宿主机已有 `tls/fullchain.pem` 和 `tls/privkey.pem`。脚本需要这两个旧文件用于备份和回滚；它不负责初始化空的 TLS 目录或启动容器。

- `cmdcs.ai` 的公有 DNS 托管在 Route 53，A 记录指向东京服务器。
- 公网 443 和本机 `127.0.0.1:443` 可访问 TK；容器内 HTTPS 监听 8443。DNS-01 验证不需要开放 80。
- 主机具备 Python 3、OpenSSL、Docker、系统 CA 信任库和 Certbot，脚本使用 `/usr/bin/openssl`、`/usr/bin/docker`。
- 修改前，在服务器 root 专用目录中备份实际的 `compose.yaml`、`.env`、TLS 文件和 `/etc/letsencrypt/renewal/cmdcs.ai.conf`。备份目录使用 `0700`，含凭据的文件使用 `0600`，不要复制到仓库。
- 保持当前应用镜像和其他配置；域名接入不需要构建或升级业务代码。

## Route 53 实例权限

1. 在 Route 53 确认 `cmdcs.ai` **公有托管区域**的 Hosted Zone ID，将模板中的 `<HOSTED_ZONE_ID>` 替换为实际 ID，不包含 `/hostedzone/` 前缀。处理后的副本也不必提交。
2. 在 IAM 创建信任 AWS 服务 **EC2** 的角色，将替换后的 JSON 添加为内联权限策略。东京角色名为 `tk-register-cmdcs-certbot`，策略名为 `CmdcsAcmeDnsValidation`。
3. 在东京 EC2 实例的 **Actions → Security → Modify IAM role** 中绑定该角色。若目标实例已有其他业务角色，应给现有角色补充此策略，避免替换后丢失原权限。

模板允许 `ListHostedZones`，允许对 change ARN 执行 `GetChange`，并将 `ChangeResourceRecordSets` 限制到指定托管区内 `_acme-challenge.cmdcs.ai` 的 **TXT** 记录，动作仅为 `UPSERT` 和 `DELETE`。Boto3 会通过实例角色取得临时凭据，无需在服务器保存长期 Access Key，也无需安装 AWS CLI。

参考：[Route 53 条件权限](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/specifying-conditions-route53.html)、[Boto3 实例角色](https://docs.aws.amazon.com/boto3/latest/guide/credentials.html#iam-roles)。

## 安装和配置 Certbot

以下命令在东京宿主机执行；安装脚本的命令从仓库根目录执行。

```sh
sudo apt-get update
sudo apt-get install -y certbot python3-certbot-dns-route53
sudo certbot plugins --text

sudo install -m 0755 certifcate/tk-register-deploy-cert /usr/local/sbin/tk-register-deploy-cert
sudo install -d -m 0755 /etc/letsencrypt/renewal-hooks/deploy
sudo ln -sfn /usr/local/sbin/tk-register-deploy-cert /etc/letsencrypt/renewal-hooks/deploy/tk-register-cmdcs-ai
```

不要在 renewal 配置里再重复登记同一个 deploy hook；这里使用 Certbot 自动发现的 `renewal-hooks/deploy/` 目录。

东京已有正式证书。对使用 `manual` 验证的现有证书，使用 Certbot 2.3 及以上的 `reconfigure` 切换验证方式：

```sh
sudo certbot reconfigure --cert-name cmdcs.ai --dns-route53 --non-interactive
```

该命令先进行测试验证，通过后保存续期配置。不要加 `-d`，不要将生产续期配置的 `server` 改为 staging，也不要为此使用 `--force-renewal`。

仅当服务器尚未申请该域名的证书时，使用以下命令申请，按提示填写联系邮箱并确认条款：

```sh
sudo certbot certonly --dns-route53 --cert-name cmdcs.ai -d cmdcs.ai
```

插件自动添加验证 TXT、等待 Route 53 生效并清理挑战记录。手动模式下仅启用定时器不能自动完成 DNS 验证。[插件说明](https://certbot-dns-route53.readthedocs.io/en/stable/)、[Certbot 配置说明](https://eff-certbot.readthedocs.io/en/stable/using.html#modifying-the-renewal-configuration-of-existing-certificates)。

## TK 接入和部署行为

在服务器现有 Compose 配置中确认宿主机 `443:8443` 映射，以及 `./tls:/etc/tk-register/tls:ro` 的目录挂载。东京还保留 `8443:8443` 映射。只调整相关项，不用示例配置覆盖整份生产 Compose 文件。

服务器私有 `.env` 中的站点地址为 `TK_REGISTER_PUBLIC_ORIGIN=https://cmdcs.ai`，不包含 `/tk-register` 路径。此项变更后需要用现有镜像重新创建容器，会有一次启动中断；日常续期只重载 Nginx。

确认当前容器正在运行后，可手动部署现有正式证书：

```sh
sudo /usr/local/sbin/tk-register-deploy-cert
```

脚本取得独占锁后，会验证证书链、域名、有效期至少剩余 24 小时，以及证书与私钥匹配；解引用 Certbot 的 `live` 软链接，将真实文件复制到临时目录，再备份并逐文件替换 TK 的证书。它保持 TLS 挂载根目录的 inode 不变。

随后执行 `docker exec tk-register nginx -t` 和 `nginx -s reload`，通过本机 443、SNI `cmdcs.ai` 的严格 TLS 校验，并核对实际证书的 SHA256 指纹。失败会尝试恢复旧文件、重载并核对旧指纹，部署状态记录失败原因和回滚结果。回滚核对允许原自签名证书，但必须匹配备份指纹；成功部署始终要求可信域名证书。

脚本只处理 `RENEWED_LINEAGE=/etc/letsencrypt/live/cmdcs.ai`；其他域名直接跳过，保留已有部署状态。不设置该环境变量时，手动运行默认处理 `cmdcs.ai`。

## 续期与验收

复用发行版提供的定时器，不再添加另一套 cron 或 timer。东京现有定时器每天检查两次，并带随机延迟；是否实际续签由 Certbot 根据证书状态判断。

```sh
sudo systemctl enable --now certbot.timer
sudo systemctl list-timers certbot.timer --all
sudo certbot certificates

sudo certbot renew --cert-name cmdcs.ai --dry-run --run-deploy-hooks \
  --non-interactive --no-random-sleep-on-renew
```

最后一个选项仅跳过本次演练的随机等待，不修改正式定时计划。`--run-deploy-hooks` 会让演练执行部署脚本，并使用**当前正式证书**，不会将临时 staging 证书部署到站点。

不能只凭 Certbot 的退出码或“模拟续期成功”判断部署完成，还要确认状态时间对应本次演练、`success` 为 `true`、实际证书正确，并检查公网健康响应：

```sh
sudo cat /var/lib/tk-register-certbot/deploy-status.json
sudo journalctl -t tk-register-certbot --since '30 minutes ago' --no-pager
sudo journalctl -u certbot.service --since '7 days ago' --no-pager
curl --fail --show-error --silent https://cmdcs.ai/tk-register/healthz
```

健康接口应返回 `{"success":true,"data":{"ready":true}}`。访问 `https://cmdcs.ai/` 应跳转到 `/tk-register`，登录页应正常加载。验收不要使用 `curl -k` 或跳过浏览器证书检查。诊断日志保留在服务器，不提交到仓库。

## 故障与恢复

- DNS 验证失败：检查实例角色是否仍绑定、Hosted Zone ID 和 TXT 名称限制是否正确、`authenticator` 是否为 `dns-route53`、服务器是否能访问 AWS 和 ACME 服务。
- 续期成功但站点仍用旧证书：检查 hook 软链接、脚本执行权限、最近部署状态、Nginx 检查结果和实际证书指纹。
- 部署失败：先检查 `rollback_success` 和 `active_fingerprint`，不要反复强制续签。
- 需要人工恢复时：暂停 `certbot.timer`，并确认没有 Certbot 或部署脚本正在执行；从受保护备份中将同一份备份的 `fullchain.pem`、`privkey.pem` 恢复到现有 TLS 目录内部，保留合理所有权和私钥 `0600` 权限，再执行 Nginx 检查和重载。**不要替换或移动已被 Docker 挂载的 TLS 根目录。**
- 若还恢复了 `.env` 或 Compose，使用对应的原镜像重新创建容器，并检查实际 Origin、端口和健康状态。不要覆盖数据库数据或其他运行配置。
- 修复完成后，重新启用 `certbot.timer`，执行完整续期演练和严格 HTTPS 检查。恢复自签名或过期证书只能作为临时回滚，不代表 HTTPS 验收通过。

部署脚本的备份保存在服务器上，并不会自动清理；按运维保留策略维护，始终保留可用的回滚证书对，且不要将其加入 Git。
