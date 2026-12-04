#!/usr/bin/env bash
# Sallyport 服务端一键安装 / 管理脚本
#
#   bash <(curl -fsSL https://raw.githubusercontent.com/RHCloud1/sallyport/main/deploy/install.sh)
#
# 装好以后再次运行（或运行 sallyport-setup）进入管理菜单：查看链接、加删用户、
# 更新、卸载。
#
# 无人值守安装：设置 SP_YES=1，并按需设置 SP_HOST SP_PORT SP_MODE(direct|cf)
# SP_CERT(acme|self) SP_DECOY SP_USER SP_CF_ONLY(y|n) SP_BBR(y|n，默认 y)
# SP_BRUTAL(y|n，默认 y)；SALLYPORT_VERSION 指定版本。
set -euo pipefail

REPO=RHCloud1/sallyport
BIN=/usr/local/bin/sallyport
SETUP=/usr/local/bin/sallyport-setup
DIR=/etc/sallyport
CFG=$DIR/server.json
UNIT=/etc/systemd/system/sallyport.service
CF_UNIT=/etc/systemd/system/sallyport-cf.service
CF_SCRIPT=/usr/local/lib/sallyport/cloudflare-only.sh
CF_PORTS="443 2053 2083 2087 2096 8443"
BBR_CONF=/etc/sysctl.d/90-sallyport-bbr.conf
BBR_MOD=/etc/modules-load.d/sallyport-bbr.conf

red() { printf '\033[31m%s\033[0m\n' "$*"; }
green() { printf '\033[32m%s\033[0m\n' "$*"; }
yellow() { printf '\033[33m%s\033[0m\n' "$*"; }
die() { red "错误：$*" >&2; exit 1; }

# ask VAR "提示" 默认值 —— SP_YES=1 或已设置环境变量时不提问
ask() {
	local var=$1 prompt=$2 def=${3:-} cur=${!1:-}
	if [ -n "$cur" ]; then return; fi
	if [ "${SP_YES:-}" = 1 ]; then
		printf -v "$var" '%s' "$def"
		return
	fi
	local ans
	if [ -n "$def" ]; then
		read -rp "$prompt [$def]: " ans </dev/tty
	else
		read -rp "$prompt: " ans </dev/tty
	fi
	printf -v "$var" '%s' "${ans:-$def}"
}

is_ip() { [[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ || $1 == *:* ]]; }

need_root() {
	[ "$(id -u)" = 0 ] || die "请用 root 运行"
	command -v systemctl >/dev/null || die "需要 systemd"
	command -v curl >/dev/null || die "需要 curl（apt install curl / yum install curl）"
}

arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	armv7* | armv8l) echo armv7 ;;
	*) die "不支持的架构 $(uname -m)" ;;
	esac
}

latest_version() {
	if [ -n "${SALLYPORT_VERSION:-}" ]; then
		echo "$SALLYPORT_VERSION"
		return
	fi
	# 包括预发布版本：取最新的一个。先整个读下来再找：管道里提前退出的
	# grep 会让 curl 写入失败，在 pipefail 下整个脚本悄悄退出。
	local json
	json=$(curl -fsSL "https://api.github.com/repos/$REPO/releases?per_page=1") ||
		die "查询最新版本失败（可以用 SALLYPORT_VERSION 指定版本）"
	sed -nE '/"tag_name"/{s/.*"tag_name": *"([^"]+)".*/\1/p;q}' <<<"$json"
}

download() {
	local ver a tmp
	ver=$(latest_version)
	[ -n "$ver" ] || die "找不到发布版本（GitHub 访问失败？可设置 SALLYPORT_VERSION）"
	a=$(arch)
	tmp=$(mktemp)
	echo "下载 sallyport $ver ($a) ..."
	curl -fL --retry 3 -o "$tmp" "https://github.com/$REPO/releases/download/$ver/sallyport-linux-$a" ||
		die "下载失败"
	install -m 755 "$tmp" "$BIN"
	rm -f "$tmp"
	curl -fsSL -o "$tmp" "https://raw.githubusercontent.com/$REPO/main/deploy/install.sh" &&
		install -m 755 "$tmp" "$SETUP"
	rm -f "$tmp"
	green "已安装 $("$BIN" version)"
}

public_ip() {
	curl -4 -fsS --max-time 5 https://api.ipify.org 2>/dev/null ||
		curl -4 -fsS --max-time 5 https://ifconfig.me 2>/dev/null || true
}

port_busy() {
	# awk 读完全部输出（grep -q 会提前退出，在 pipefail 下结果不可靠）
	ss -ltnH 2>/dev/null | awk -v re="[:.]$1\$" '$4 ~ re {f = 1} END {exit !f}'
}

open_firewall() {
	local p=$1
	if command -v ufw >/dev/null && [[ $(ufw status 2>/dev/null) == *"Status: active"* ]]; then
		ufw allow "$p/tcp" >/dev/null && echo "ufw 已放行 $p/tcp"
	fi
	if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
		firewall-cmd --permanent --add-port="$p/tcp" >/dev/null && firewall-cmd --reload >/dev/null &&
			echo "firewalld 已放行 $p/tcp"
	fi
}

# 线路丢包时，Linux 默认的 cubic 把每个丢包都当成拥塞而不断降速，丢包
# 一多几乎发不出数据；BBR 按实测带宽和延迟发送，丢包线路上快得多。只在
# 还是 cubic/reno 时切换，别人调过的不动；容器里改不了内核参数就跳过。
enable_bbr() {
	[[ ${SP_BBR:-y} == [nN] ]] && return
	local cur
	cur=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null || true)
	if [ "$cur" = bbr ]; then
		echo "BBR 已开启"
		return
	fi
	if [ -n "$cur" ] && [ "$cur" != cubic ] && [ "$cur" != reno ]; then
		echo "拥塞控制是 $cur，保持不变"
		return
	fi
	if systemd-detect-virt -cq 2>/dev/null; then
		yellow "容器环境，无法开启 BBR（丢包多的线路会比较慢）"
		return
	fi
	modprobe tcp_bbr 2>/dev/null || true
	if [[ " $(sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null) " != *" bbr "* ]]; then
		yellow "内核不支持 BBR，跳过（丢包多的线路会比较慢）"
		return
	fi
	echo tcp_bbr >"$BBR_MOD"
	printf 'net.core.default_qdisc = fq\nnet.ipv4.tcp_congestion_control = bbr\n' >"$BBR_CONF"
	if sysctl -q -p "$BBR_CONF"; then
		green "已开启 BBR（改善丢包线路的速度）"
	else
		yellow "开启 BBR 失败，跳过"
	fi
}

# 客户端打开「暴力加速」时，服务端按客户端给的带宽发送、丢包也不降速
# （TCP Brutal，Hysteria 的同名算法）。需要 tcp-brutal 内核模块，用它官方
# 的脚本经 DKMS 编译安装；装不上也不影响使用，只是暴力加速不生效。
have_brutal() {
	[[ " $(sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null) " == *" brutal "* ]]
}

ask_brutal() {
	have_brutal && return
	if systemd-detect-virt -cq 2>/dev/null; then
		SP_BRUTAL=n
		return
	fi
	ask SP_BRUTAL "安装 Brutal 加速模块（客户端「暴力加速」要用，需编译 1 到 3 分钟）？y/n" y
}

install_brutal() {
	if have_brutal; then
		echo "Brutal 模块已安装"
		return
	fi
	if systemd-detect-virt -cq 2>/dev/null; then
		yellow "容器环境装不了内核模块，暴力加速不可用"
		return
	fi
	[[ ${SP_BRUTAL:-y} == [nN] ]] && return
	echo "安装 Brutal 模块（tcp-brutal 官方脚本）..."
	local tmp
	tmp=$(mktemp)
	if curl -fsSL -o "$tmp" https://tcp.hy2.sh/ && bash "$tmp"; then
		green "Brutal 模块已安装"
	else
		yellow "Brutal 模块安装失败，暴力加速不可用（其他功能不受影响）"
	fi
	rm -f "$tmp"
}

write_unit() {
	cat >"$UNIT" <<EOF
[Unit]
Description=Sallyport
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$BIN server -c $CFG
ExecReload=/bin/kill -HUP \$MAINPID
Restart=always
RestartSec=3
User=sallyport
AmbientCapabilities=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$DIR/acme
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
}

write_cf_only() {
	local port=$1
	mkdir -p "$(dirname "$CF_SCRIPT")"
	curl -fsSL -o "$CF_SCRIPT" "https://raw.githubusercontent.com/$REPO/main/deploy/cloudflare-only.sh" ||
		die "下载 cloudflare-only.sh 失败"
	chmod 755 "$CF_SCRIPT"
	cat >"$CF_UNIT" <<EOF
[Unit]
Description=Sallyport: only Cloudflare may reach port $port
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$CF_SCRIPT $port

[Install]
WantedBy=multi-user.target
EOF
	systemctl daemon-reload
	systemctl enable --now sallyport-cf >/dev/null
	green "端口 $port 现在只接受 Cloudflare 的连接（开机自动生效）"
}

show_links() {
	echo
	green "======== 客户端导入链接 ========"
	"$BIN" link -c "$CFG" | while IFS= read -r line; do
		echo "$line"
		if [[ $line == sallyport://* ]] && command -v qrencode >/dev/null; then
			qrencode -t ANSIUTF8 "$line"
		fi
	done
	echo "复制整条 sallyport:// 链接到客户端导入即可。"
	command -v qrencode >/dev/null || echo "（装上 qrencode 可以显示二维码）"
}

do_install() {
	need_root
	if [ -f "$CFG" ] && [ "${SP_YES:-}" != 1 ]; then
		local yn
		read -rp "已有配置 $CFG，重新安装会覆盖（用户和密钥都会重建），继续？[y/N]: " yn </dev/tty
		[[ $yn == [yY] ]] || exit 0
	fi

	local def_ip
	def_ip=$(public_ip)
	echo
	echo "=== 1/5 服务器地址 ==="
	echo "填域名或 IP。用 Cloudflare 或自动申请证书都需要域名（先解析到本机）。"
	ask SP_HOST "域名或 IP" "$def_ip"
	[ -n "$SP_HOST" ] || die "地址不能为空"

	echo
	echo "=== 2/5 连接方式 ==="
	echo "  1) 直连本机（默认）"
	echo "  2) 经 Cloudflare CDN（域名需开启橙色云，SSL 模式设为 Full）"
	local m
	if [ -z "${SP_MODE:-}" ]; then
		ask m "选择" 1
		case $m in 2) SP_MODE=cf ;; *) SP_MODE=direct ;; esac
	fi
	if [ "$SP_MODE" = cf ] && is_ip "$SP_HOST"; then
		die "Cloudflare 模式需要域名"
	fi

	echo
	echo "=== 3/5 端口 ==="
	[ "$SP_MODE" = cf ] && echo "Cloudflare 只转发这些 HTTPS 端口：$CF_PORTS"
	ask SP_PORT "端口" 443
	[[ $SP_PORT =~ ^[0-9]+$ ]] && [ "$SP_PORT" -ge 1 ] && [ "$SP_PORT" -le 65535 ] || die "端口无效"
	if [ "$SP_MODE" = cf ] && ! [[ " $CF_PORTS " == *" $SP_PORT "* ]]; then
		die "Cloudflare 不转发端口 $SP_PORT"
	fi
	systemctl stop sallyport 2>/dev/null || true
	port_busy "$SP_PORT" && die "端口 $SP_PORT 已被占用（ss -ltnp | grep :$SP_PORT 查看）"

	echo
	echo "=== 4/5 证书 ==="
	if [ "$SP_MODE" = direct ] && ! is_ip "$SP_HOST" && [ "$SP_PORT" = 443 ]; then
		echo "  1) 自动申请 Let's Encrypt 证书（默认；域名须已解析到本机，443 端口对外开放）"
		echo "  2) 自签证书 + 客户端固定指纹"
		if [ -z "${SP_CERT:-}" ]; then
			local c
			ask c "选择" 1
			case $c in 2) SP_CERT=self ;; *) SP_CERT=acme ;; esac
		fi
	else
		SP_CERT=self
		if [ "$SP_MODE" = cf ]; then
			echo "使用自签源站证书（Cloudflare SSL 模式请设为 Full，不要用 Full (strict)）"
		else
			echo "使用自签证书，客户端通过链接里的指纹校验（不需要域名）"
		fi
	fi

	echo
	echo "=== 5/5 其他 ==="
	ask SP_DECOY "伪装站地址，如 http://127.0.0.1:8080（不需要就直接回车）" ""
	ask SP_USER "第一个用户名" user1
	[[ $SP_USER =~ ^[A-Za-z0-9._-]+$ ]] || die "用户名只能用字母、数字和 . _ -"
	ask_brutal

	download

	id sallyport >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin sallyport
	rm -rf "$DIR"
	mkdir -p "$DIR/acme"
	chown sallyport:sallyport "$DIR/acme"
	chmod 700 "$DIR/acme"

	local pin="" tls="" share_host=$SP_HOST
	if [ "$SP_CERT" = self ]; then
		pin=$("$BIN" gencert -host "$SP_HOST" -dir "$DIR")
		chgrp sallyport "$DIR/key.pem"
		chmod 640 "$DIR/key.pem"
		tls="\"tls_cert\": \"$DIR/cert.pem\", \"tls_key\": \"$DIR/key.pem\","
		# 经 Cloudflare 时客户端看到的是 Cloudflare 的证书，不固定指纹
		[ "$SP_MODE" = cf ] && pin=""
	else
		tls="\"acme_domain\": \"$SP_HOST\", \"acme_cache\": \"$DIR/acme\","
	fi
	local decoy=""
	[ -n "$SP_DECOY" ] && decoy="\"decoy\": \"$SP_DECOY\","
	local pinjson=""
	[ -n "$pin" ] && pinjson=", \"pin\": \"$pin\""
	cat >"$CFG" <<EOF
{
  "listen": ":$SP_PORT",
  $tls
  $decoy
  "users": [],
  "share": { "server": "$share_host", "port": $SP_PORT$pinjson }
}
EOF
	"$BIN" user add "$SP_USER" -c "$CFG" >/dev/null
	chgrp sallyport "$CFG"
	chmod 640 "$CFG"

	enable_bbr
	install_brutal
	write_unit
	systemctl daemon-reload
	systemctl enable sallyport >/dev/null
	systemctl restart sallyport
	sleep 2
	systemctl is-active --quiet sallyport || {
		journalctl -u sallyport -n 20 --no-pager
		die "服务没有启动，见上面的日志"
	}
	open_firewall "$SP_PORT"

	if [ "$SP_CERT" = acme ]; then
		echo "申请证书中（最多一分钟）..."
		local code
		code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 60 --resolve "$SP_HOST:443:127.0.0.1" "https://$SP_HOST/" || true)
		if [ "$code" = 404 ] || [ "$code" = 200 ]; then
			green "证书已就绪"
		else
			yellow "证书还没申请下来：确认域名解析到本机、443 端口对外开放，然后看 journalctl -u sallyport"
		fi
	fi

	if [ "$SP_MODE" = cf ]; then
		ask SP_CF_ONLY "只允许 Cloudflare 访问端口 $SP_PORT（别人扫 IP 看不到服务）？[y/N]" n
		[[ $SP_CF_ONLY == [yY] ]] && write_cf_only "$SP_PORT"
	fi

	green "安装完成"
	show_links
}

do_add() {
	local n
	read -rp "新用户名: " n </dev/tty
	[[ $n =~ ^[A-Za-z0-9._-]+$ ]] || die "用户名只能用字母、数字和 . _ -"
	"$BIN" user add "$n" -c "$CFG" >/dev/null
	systemctl reload sallyport
	"$BIN" link -c "$CFG" "$n"
}

do_del() {
	echo "现有用户："
	"$BIN" user list -c "$CFG"
	local n
	read -rp "删除哪个用户: " n </dev/tty
	"$BIN" user del "$n" -c "$CFG"
	systemctl reload sallyport
	green "已删除 $n，他的连接已断开"
}

do_uninstall() {
	local yn
	read -rp "确定卸载并删除全部配置？[y/N]: " yn </dev/tty
	[[ $yn == [yY] ]] || return
	systemctl disable --now sallyport sallyport-cf 2>/dev/null || true
	rm -f "$UNIT" "$CF_UNIT" "$BIN" "$SETUP" "$BBR_CONF" "$BBR_MOD"
	rm -rf "$DIR" "$(dirname "$CF_SCRIPT")"
	systemctl daemon-reload
	userdel sallyport 2>/dev/null || true
	green "已卸载（Cloudflare 防火墙规则重启后消失，或运行 iptables -F SALLYPORT_CF）"
}

menu() {
	need_root
	while true; do
		echo
		echo "===== Sallyport 管理 ====="
		systemctl is-active --quiet sallyport && green "状态：运行中 ($("$BIN" version))" || red "状态：未运行"
		echo "  1) 查看客户端链接"
		echo "  2) 添加用户"
		echo "  3) 删除用户"
		echo "  4) 更新程序"
		echo "  5) 重启服务"
		echo "  6) 查看日志"
		echo "  7) 重新安装"
		echo "  8) 卸载"
		echo "  0) 退出"
		local c
		read -rp "选择: " c </dev/tty
		case $c in
		1) show_links ;;
		2) do_add ;;
		3) do_del ;;
		4) download && enable_bbr && systemctl restart sallyport && green "已更新并重启" ;;
		5) systemctl restart sallyport && green "已重启" ;;
		6) journalctl -u sallyport -n 50 --no-pager ;;
		7) do_install; return ;;
		8) do_uninstall; return ;;
		0) return ;;
		esac
	done
}

if [ -f "$CFG" ] && [ -x "$BIN" ] && [ "${SP_YES:-}" != 1 ]; then
	menu
else
	do_install
fi
