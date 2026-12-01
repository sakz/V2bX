# VPS 调优基线(R1)

目标:弱 CPU/小内存 VPS 上最大化总吞吐与单用户速度。以下按收益排序,
全部为宿主级配置,应用无法替代。

## 1. UDP 缓冲(hy2/Hysteria2 节点必做,收益最大)

QUIC 高带宽/高延迟线路上,默认 208KB 收发缓冲是吞吐坍塌的第一原因。

```sh
cat > /etc/sysctl.d/99-v2bx.conf <<'EOF'
net.core.rmem_max=16777216
net.core.wmem_max=16777216
EOF
sysctl --system
```

验证:`sysctl net.core.rmem_max`。V2bX 也会在应用内对 hy2 socket 请求
16MB 并在受限时提示,但内核上限必须由 sysctl 抬高。

## 2. TCP:BBR + fq

```conf
# 追加到 /etc/sysctl.d/99-v2bx.conf
net.ipv4.tcp_congestion_control=bbr
net.core.default_qdisc=fq
net.ipv4.tcp_notsent_lowat=131072
net.core.somaxconn=4096
```

`tcp_bbr` 模块需要内核 ≥4.9:`modprobe tcp_bbr`。

## 3. 文件描述符

```ini
# /etc/systemd/system/V2bX.service.d/limits.conf
[Service]
LimitNOFILE=1048576
```

## 4. xray BufferSize 权衡(C5)

`XrayOptions.BufferSize` 单位 KB/连接,默认 64:

| 场景 | 建议 | 原因 |
|---|---|---|
| 弱 CPU 小内存、多用户多连接 | 16~32 | 内存省,syscall 略增 |
| 大带宽压吞吐、连接少 | 256~512 | readv/writev 密度下降(profile 中 writev 占 57% CPU) |

## 5. 内存上限(R2)

程序启动时会自动应用软内存上限(优先级:`Performance.MemoryLimitMB` 配置 >
cgroup 上限 ×0.9 > 宿主内存 ×0.85),`GOMEMLIMIT` 环境变量设置时跳过。
小内存机器无需手工设置;需要覆盖时在配置中加:

```json
{
  "Performance": { "MemoryLimitMB": 512, "GCPercent": 200 }
}
```
