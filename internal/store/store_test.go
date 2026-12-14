package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mojimusi/UWatch/internal/model"
)

func setupTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMultiPlatformConcurrentAllocationAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := setupTestStore(t)

	// 创建 2 个地址池分组：shared（3 个 BSC 地址）与 partner（1 个专属 BSC 地址）
	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "shared", Name: "共享池", Strategy: model.StrategyIdleFirst})
	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "partner", Name: "合伙人专属", Strategy: model.StrategyIdleFirst})

	sharedAddrs := []string{
		"0x1111111111111111111111111111111111111111",
		"0x2222222222222222222222222222222222222222",
		"0x3333333333333333333333333333333333333333",
	}
	for i, a := range sharedAddrs {
		if _, err := st.UpsertWalletAddress(ctx, model.WalletAddress{
			GroupID: "shared", Chain: "bsc", Address: a, CanonicalHex: a, Label: fmt.Sprintf("S%d", i+1), Enabled: true,
		}); err != nil {
			t.Fatalf("写入共享地址失败: %v", err)
		}
	}
	partnerAddr := "0x9999999999999999999999999999999999999999"
	if _, err := st.UpsertWalletAddress(ctx, model.WalletAddress{
		GroupID: "partner", Chain: "bsc", Address: partnerAddr, CanonicalHex: partnerAddr, Label: "P1", Enabled: true,
	}); err != nil {
		t.Fatalf("写入专属地址失败: %v", err)
	}

	// 注册 3 个平台：appA & appB 共享 shared，appC 独占 partner
	_ = st.UpsertApp(ctx, model.App{AppID: "app_a", Name: "EastFlow", WalletGroupID: "shared", MatchMode: model.MatchModeExact, AmountStepMicro: 10_000, Enabled: true})
	_ = st.UpsertApp(ctx, model.App{AppID: "app_b", Name: "CardShop", WalletGroupID: "shared", MatchMode: model.MatchModeExact, AmountStepMicro: 10_000, Enabled: true})
	_ = st.UpsertApp(ctx, model.App{AppID: "app_c", Name: "Partner", WalletGroupID: "partner", MatchMode: model.MatchModeTolerance, ToleranceMicro: 50_000, AmountStepMicro: 100_000, Enabled: true})

	// 1. 先验证前 3 笔同金额 10 USDT 订单，因为有 3 个空闲地址，全部应获得“零尾数原价 10 USDT”并分到 3 个不同地址！
	usedAddrs := make(map[string]bool)
	for i := 0; i < 3; i++ {
		appID := "app_a"
		if i == 1 {
			appID = "app_b"
		}
		ord, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
			AppID: appID, MerchantOrderID: fmt.Sprintf("idle_%d", i),
			Chain: "bsc", Token: "USDT", BaseAmountMicro: 10 * model.AmountScale,
		})
		if err != nil {
			t.Fatalf("第 %d 笔空闲分配失败: %v", i, err)
		}
		if ord.ExpectedAmountMicro != 10*model.AmountScale {
			t.Fatalf("空闲地址应免加小数尾数: got=%d", ord.ExpectedAmountMicro)
		}
		usedAddrs[ord.CanonicalHex] = true
	}
	if len(usedAddrs) != 3 {
		t.Fatalf("期望分散到 3 个不同地址，实际仅用了 %d 个", len(usedAddrs))
	}

	// 2. 50 并发压测：appA + appB 同时下 50 笔 10 USDT，断言绝无重复 (address, expected_amount) 槽位冲突
	var wg sync.WaitGroup
	slots := make(map[string]bool)
	var slotMu sync.Mutex
	errCh := make(chan error, 50)

	for i := 0; i < 50; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			appID := "app_a"
			if idx%2 == 1 {
				appID = "app_b"
			}
			ord, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
				AppID: appID, MerchantOrderID: fmt.Sprintf("conc_%d", idx),
				Chain: "bsc", Token: "USDT", BaseAmountMicro: 10 * model.AmountScale,
			})
			if err != nil {
				errCh <- err
				return
			}
			if ord.CanonicalHex == partnerAddr {
				errCh <- fmt.Errorf("共享池平台越权分配到了合伙人专属地址")
				return
			}
			key := fmt.Sprintf("%s:%d", ord.CanonicalHex, ord.ExpectedAmountMicro)
			slotMu.Lock()
			if slots[key] {
				errCh <- fmt.Errorf("检测到并发撞单槽位冲突: %s", key)
			}
			slots[key] = true
			slotMu.Unlock()
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发压测失败: %v", err)
	}

	// 3. 验证 app_c（容差模式 tolerance=0.05，步长=0.1）两笔同价订单保持 >= 0.1 零重叠间距且落入专属地址
	o1, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
		AppID: "app_c", MerchantOrderID: "tol_1", Chain: "bsc", Token: "USDT", BaseAmountMicro: 19 * model.AmountScale,
	})
	if err != nil {
		t.Fatalf("app_c 首单失败: %v", err)
	}
	o2, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
		AppID: "app_c", MerchantOrderID: "tol_2", Chain: "bsc", Token: "USDT", BaseAmountMicro: 19 * model.AmountScale,
	})
	if err != nil {
		t.Fatalf("app_c 次单失败: %v", err)
	}
	if o1.CanonicalHex != partnerAddr || o2.CanonicalHex != partnerAddr {
		t.Fatalf("app_c 未分配到专属地址")
	}
	if o2.ExpectedAmountMicro-o1.ExpectedAmountMicro < 100_000 {
		t.Fatalf("容差模式相邻金额间距不足 0.1U: o1=%d o2=%d", o1.ExpectedAmountMicro, o2.ExpectedAmountMicro)
	}
}

func TestAddressDailyLimitAndGracefulDisable(t *testing.T) {
	ctx := context.Background()
	st := setupTestStore(t)

	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "default", Name: "默认池", Strategy: model.StrategyIdleFirst})
	_ = st.UpsertApp(ctx, model.App{AppID: "demo", Name: "Demo", WalletGroupID: "default", Enabled: true})

	id1, _ := st.UpsertWalletAddress(ctx, model.WalletAddress{
		GroupID: "default", Chain: "tron",
		Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", CanonicalHex: "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c",
		DailyLimitMicro: 100 * model.AmountScale, Enabled: true,
	})
	_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{
		GroupID: "default", Chain: "tron",
		Address: "TEkxiTehnzSmSe2XqrBj4w32RUN966rdz8", CanonicalHex: "0x3487b63d30b5b2c87fb7ffa8bcfade38eaac1abe",
		DailyLimitMicro: 1000 * model.AmountScale, Enabled: true,
	})

	// 1. 下 1 笔 80U 占掉地址 1 额度，再下 1 笔 50U（80+50 > 100）应自动切到地址 2
	ord1, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
		AppID: "demo", MerchantOrderID: "lim_1", Chain: "tron", Token: "USDT", BaseAmountMicro: 80 * model.AmountScale,
	})
	if err != nil {
		t.Fatalf("lim_1 失败: %v", err)
	}
	ord2, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
		AppID: "demo", MerchantOrderID: "lim_2", Chain: "tron", Token: "USDT", BaseAmountMicro: 50 * model.AmountScale,
	})
	if err != nil {
		t.Fatalf("lim_2 失败: %v", err)
	}
	if ord1.CanonicalHex == ord2.CanonicalHex {
		t.Fatalf("触发每日限额后未切到池内另一个地址")
	}

	// 2. 平滑停用地址 1：旧单 ord1 仍在监听列表中不丢单，新单不再分配到地址 1
	if err := st.SetWalletAddressEnabled(ctx, id1, false); err != nil {
		t.Fatalf("停用地址失败: %v", err)
	}
	watchable, err := st.ListWatchableOrders(ctx, "tron", time.Now().Unix())
	if err != nil || len(watchable) != 2 {
		t.Fatalf("停用地址后在途旧单丢失: got=%d err=%v", len(watchable), err)
	}
	ord3, _, err := st.AllocateAndCreateOrder(ctx, CreateOrderParams{
		AppID: "demo", MerchantOrderID: "lim_3", Chain: "tron", Token: "USDT", BaseAmountMicro: 10 * model.AmountScale,
	})
	if err != nil {
		t.Fatalf("lim_3 失败: %v", err)
	}
	if ord3.CanonicalHex == "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c" {
		t.Fatalf("已停用地址仍被分配了新订单")
	}
}
