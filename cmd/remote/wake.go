package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/mesh"
)

// runWake wakes a host and waits for it. Like runPeers it does not join the
// network.
func runWake(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wake", flag.ExitOnError)
	defControl, defKey := joinDefaults()
	control := fs.String("control", defControl, "协调服务器地址或加入码（或 $REMOTE_CONTROL）")
	authKey := fs.String("authkey", defKey, "加入网络用的密钥（或 $REMOTE_AUTHKEY）")
	wait := fs.Duration("wait", 3*time.Minute, "最多等它上线多久（0 = 不等）")
	fs.Parse(args)
	name := strings.ToLower(fs.Arg(0))
	if fs.NArg() > 1 {
		fs.Parse(fs.Args()[1:]) // options after the name
	}
	if name == "" || fs.NArg() > 0 && strings.ToLower(fs.Arg(0)) != name {
		return errors.New("用法: remote wake 主机名 [参数...]")
	}
	*control, *authKey = normalizeControl(*control, *authKey)
	if *control == "" || *authKey == "" {
		return errors.New("需要 -control 和 -authkey（协调服务器启动时会打印）")
	}
	find := func() (coord.Node, error) {
		nodes, err := listNodes(ctx, *control, *authKey)
		if err != nil {
			return coord.Node{}, err
		}
		for _, n := range nodes {
			if n.Name == name || n.IP == name {
				return n, nil
			}
		}
		return coord.Node{}, fmt.Errorf("网络里没有叫 %s 的设备（用 remote peers 查看）", name)
	}
	n, err := find()
	if err != nil {
		return err
	}
	// A host that has just gone to sleep still counts as online for a
	// moment, so it is called in any case.
	seen := n.LastSeen
	res, err := mesh.Wake(ctx, http.DefaultClient, *control, *authKey, n)
	if errors.Is(err, mesh.ErrCannotWake) {
		return fmt.Errorf("%s 还没有上报过网卡地址：它要先用这个版本上线一次", n.Name)
	}
	if err != nil {
		return err
	}
	if !res.Reached() {
		return fmt.Errorf("没有设备能唤醒 %s：唤醒信号只能从它所在的局域网里发出，那里要有一台开着的、加入了网络的设备", n.Name)
	}
	var from []string
	if res.Here {
		from = append(from, "本机")
	}
	if res.Coordinator {
		from = append(from, "协调服务器")
	}
	fmt.Printf("已发出唤醒信号（%s）\n", strings.Join(append(from, res.Via...), "、"))
	if *wait <= 0 {
		return nil
	}
	fmt.Printf("等 %s 上线…\n", n.Name)
	start := time.Now()
	for time.Since(start) < *wait {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
		if n, err := find(); err == nil && n.Online && n.LastSeen.After(seen) {
			fmt.Printf("%s 已上线（用了 %v）\n", n.Name, time.Since(start).Round(time.Second))
			return nil
		}
	}
	return fmt.Errorf("等了 %v，%s 还没有上线。请检查它的网络唤醒设置（见 README 的“远程开机”）", *wait, n.Name)
}
