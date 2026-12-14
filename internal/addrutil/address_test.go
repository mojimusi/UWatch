package addrutil

import (
	"math/big"
	"testing"

	"github.com/mojimusi/UWatch/internal/model"
)

func TestTronAddressCodec(t *testing.T) {
	// 官方 TRON USDT 合约地址：TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t <-> 0xa614f803b6fd780986a42c78ec9c7f77e6ded13c
	const tronUSDT = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
	const expectedHex = "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c"

	gotHex, err := TronBase58ToHex20(tronUSDT)
	if err != nil {
		t.Fatalf("TronBase58ToHex20 失败: %v", err)
	}
	if gotHex != expectedHex {
		t.Fatalf("解码结果不符: got=%s want=%s", gotHex, expectedHex)
	}

	gotB58, err := Hex20ToTronBase58(expectedHex)
	if err != nil {
		t.Fatalf("Hex20ToTronBase58 失败: %v", err)
	}
	if gotB58 != tronUSDT {
		t.Fatalf("重编码 Base58 不符: got=%s want=%s", gotB58, tronUSDT)
	}

	// 破坏最后一位校验和应当严格拒绝
	if _, err := TronBase58ToHex20("TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6u"); err == nil {
		t.Fatalf("期望非法校验和 TRON 地址报错，但通过了")
	}

	// Event Topic 编解码
	topic, err := EncodeTopicAddress(expectedHex)
	if err != nil {
		t.Fatalf("EncodeTopicAddress 失败: %v", err)
	}
	if DecodeTopicAddress(topic) != expectedHex {
		t.Fatalf("Topic 往返还原不一致: got=%s", DecodeTopicAddress(topic))
	}
}

func TestAmountMicroPrecision(t *testing.T) {
	cases := map[string]int64{
		"10":        10_000_000,
		"19.9":      19_900_000,
		"10.01":     10_010_000,
		"0.000001":  1,
		"9999.1234": 9_999_123_400,
	}
	for in, want := range cases {
		got, err := model.ParseAmountMicro(in)
		if err != nil || got != want {
			t.Fatalf("ParseAmountMicro(%q) = (%d, %v), want %d", in, got, err, want)
		}
		if model.FormatAmountMicro(got) != in {
			t.Fatalf("FormatAmountMicro(%d) = %q, want %q", got, model.FormatAmountMicro(got), in)
		}
	}

	// BSC 18 decimals: 19.5 USDT = 19.5 * 10^18
	bscRaw, _ := new(big.Int).SetString("19500000000000000000", 10)
	micro, err := model.RawBigIntToMicro(bscRaw, 18)
	if err != nil || micro != 19_500_000 {
		t.Fatalf("BSC 18 decimals 换算错误: got=%d err=%v", micro, err)
	}
}
