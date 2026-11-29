## 服务端一键安装

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/RHCloud1/sallyport/main/deploy/install.sh)
```

按提示填写域名或 IP、端口和连接方式，其余自动完成。装完会打印 `sallyport://` 导入链接。
再次运行同一条命令（或 `sallyport-setup`）进入管理菜单：查看链接、加删用户、更新、卸载。

## 客户端

| 平台 | 文件 | 用法 |
|---|---|---|
| Windows | `Sallyport-windows-*.zip` | 解压运行 `Sallyport.exe`，复制链接后右键托盘图标 →「从剪贴板导入链接」，左键点图标开关 |
| Android | `Sallyport-*.apk` | 复制链接 → 点「从剪贴板导入链接」→ 点圆形按钮 |
| 软路由 OpenWrt | `sallyport-linux-<架构>` + `sallyport-openwrt.init` | 见 init 文件里的说明，配合 PassWall / OpenClash 的 SOCKS5 节点 |
| 命令行 | `sallyport-linux-*` / `sallyport-windows-amd64.exe` | `sallyport client -link "sallyport://..." -mode rule` |

规则模式：国内网站和局域网直连，其余走代理。全局模式：全部走代理。

`SHA256SUMS` 是各文件的校验值。
