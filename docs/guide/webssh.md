# WebSSH 终端

在「节点管理」点击「终端」，输入面板管理员密码，即可用专用密钥登录节点的 root。支持多节点标签页，最小化会保持连接。关闭标签或「全部断开」会结束相应连接。

默认关闭。授权后，能登录面板并通过密码复核的所有管理员都能操作该机器的 root。请先核对管理员名单，限制管理面板的访问来源。保管好主控私钥，禁止把它放进网页目录。

## 首次启用

面板和 Agent 均需 v0.26.0 或更新版本。浏览器使用 HTTPS，Agent 地址以 `https://` 开头。反向代理需要支持 [WebSocket 和 gRPC](./proxy.md)。节点 SSH 服务需允许本机通过公钥登录 root，且已有 Ed25519 主机密钥。无需开启密码登录或对公网开放 SSH。

下面以节点 ID 12、默认服务名和 SSH 端口 22 为例。两台机器上的操作都用 root 执行。

### 1. 在主控生成专用密钥

每个节点使用不同密钥。已有同名文件时先确认归属，切勿覆盖。

```bash
install -d -o root -g nekopass -m 0750 /etc/nekopass/webssh
cd /etc/nekopass/webssh
ssh-keygen -t ed25519 -N '' -f 12.key -C nekopass-node-12
chown root:nekopass 12.key
chmod 0640 12.key
cat 12.key.pub
```

用 `systemctl edit nekopass` 在主控添加以下设置，所有节点共用同一个密钥目录。

```ini
[Service]
Environment=NEKOPASS_WEBSSH_DIR=/etc/nekopass/webssh
```

### 2. 在节点授权

通过已有可信 SSH 会话或服务商控制台编辑 `/root/.ssh/authorized_keys`，保留原有内容，另起一行写入以下限制和上一步的整行公钥。请替换示例占位内容。

```text
from="127.0.0.1",restrict,pty ssh-ed25519 替换为公钥正文 nekopass-node-12
```

确保目录权限为 0700、文件为 0600，均归 root 所有。运行 `cat /etc/ssh/ssh_host_ed25519_key.pub`，将这行主机公钥通过可信渠道带回主控。不要复制没有 .pub 后缀的文件。

用 `systemctl edit nekopass-agent` 添加本机 SSH 端口，再执行 `systemctl restart nekopass-agent`。只会连接 127.0.0.1，端口由节点管理员指定。

```ini
[Service]
Environment=NEKOPASS_WEBSSH_PORT=22
```

### 3. 在主控固定主机公钥

将刚才核对的主机公钥单独一行保存到 `/etc/nekopass/webssh/12.host`。执行以下命令。只在首次修改服务环境时需要重启面板。

```bash
chown root:nekopass /etc/nekopass/webssh/12.host
chmod 0640 /etc/nekopass/webssh/12.host
systemctl restart nekopass
```

## 断开与撤销

闲置 10 分钟或连接满 30 分钟断开。主控每 3 秒复核登录状态、管理员权限、节点状态及密钥。日志可用 `journalctl -u nekopass -g WebSSH` 查看，记录管理员 ID、节点 ID、来源 IP 和连接事件，终端内容不写入面板日志。

撤销时先移走主控对应的 .host 文件，再从节点 authorized_keys 移除这把专用公钥，撤销 Agent 的端口设置并重启 Agent。删除或复用节点 ID 前也要完成这一步。重装系统后请重新核对主机公钥。
