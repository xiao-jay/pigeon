package bond

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"pigeon/config"
	"pigeon/pkg/framework"
	"strconv"
	"strings"
	"time"

	"github.com/axgle/mahonia"
	"github.com/robfig/cron/v3"
)

const Name = "bond"

// StockMonitor 股票监控器
type StockMonitor struct {
	stocks map[string]*StockInfo
	Cron   string `json:"cron"`
}

// StockInfo 股票信息
type StockInfo struct {
	Name       string
	AlertPrice float64
	BuyReason  string
}

// StockData 实时股票数据
type StockData struct {
	Name  string
	Price float64
	Time  string
}

func New(arguments config.Arguments) framework.Plugin {
	// log.Println("bond plugin init", Arguments)

	sm := &StockMonitor{
		Cron:   arguments["cron"].(string),
		stocks: make(map[string]*StockInfo),
	}

	bondList := arguments["bonds"].([]interface{})
	for _, bondItem := range bondList {
		bond := bondItem.(map[interface{}]interface{})
		code := bond["code"].(string)

		price, err := toFloat64(bond["price"])
		if err != nil {
			log.Printf("跳过 %s(%v)，价格解析失败: %v", code, bond["name"], err)
			continue
		}

		stockInfo := &StockInfo{
			Name:       bond["name"].(string),
			AlertPrice: price,
		}
		if reason, ok := bond["reason"]; ok {
			stockInfo.BuyReason = reason.(string)
		}
		sm.stocks[code] = stockInfo
	}

	return sm
}

// toFloat64 兼容 yaml 把 price 解析成 int / float / string 的各种情况
func toFloat64(v interface{}) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case uint64:
		return float64(n), nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0, fmt.Errorf("无法把 %q 转成数字", n)
		}
		return f, nil
	default:
		return 0, fmt.Errorf("不支持的价格类型 %T", v)
	}
}

func (sm StockMonitor) Name() string {
	return Name
}

// SendMessage send msg to channel
func (sm StockMonitor) SendMessage(bindMsg interface{}, Msg chan config.Msg) error {
	msgjson := bindMsg.(string)
	msg := config.Msg{
		Title:       Name,
		Description: msgjson,
		Channel:     9,
	}

	Msg <- msg
	return nil
}

func (sm StockMonitor) Run(Msg chan config.Msg, config config.Config, c *cron.Cron) error {
	_, err := c.AddFunc(sm.Cron, func() {
		log.Printf("%s 开始执行任务", Name)
		msg := sm.CheckAlerts()
		if msg == "" {
			log.Println("no need bond remainder")
			return
		}
		if err := sm.SendMessage(msg, Msg); err != nil {
			log.Println(err)
		}
	})
	if err != nil {
		return err
	}
	return nil
}

// NewStockMonitor 创建新的股票监控器
func NewStockMonitor() *StockMonitor {
	return &StockMonitor{
		stocks: make(map[string]*StockInfo),
	}
}

// AddStockAlert 添加股票提醒
func (sm *StockMonitor) AddStockAlert(stockCode string, alertPrice float64, stockName string) {
	sm.stocks[stockCode] = &StockInfo{
		Name:       stockName,
		AlertPrice: alertPrice,
	}
	fmt.Printf("✅ 已添加监控: %s(%s), 提醒价格: %.2f元\n", stockName, stockCode, alertPrice)
}

// tencentCode 构造腾讯行情代码：6/5 开头为沪市，hk 开头为港股，其余为深市
func tencentCode(stockCode string) string {
	if strings.HasPrefix(stockCode, "hk") {
		return stockCode
	}
	if strings.HasPrefix(stockCode, "6") || strings.HasPrefix(stockCode, "5") {
		return "sh" + stockCode
	}
	return "sz" + stockCode
}

// GetStockPrice 获取股票实时价格（腾讯财经API，A股/港股通用，无需 Referer）
func (sm *StockMonitor) GetStockPrice(stockCode string) (*StockData, error) {
	code := tencentCode(stockCode)
	url := fmt.Sprintf("https://qt.gtimg.cn/q=%s", code)

	client := &http.Client{Timeout: 10 * time.Second}

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("接口返回异常状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	// 腾讯返回 GBK 编码，先转 UTF-8
	// 数据格式: v_sh600036="1~招商银行~600036~42.51~42.47~...";
	decoder := mahonia.NewDecoder("gbk")
	if decoder == nil {
		return nil, fmt.Errorf("不支持的编码: gbk")
	}
	dataStr := decoder.ConvertString(string(body))

	start := strings.Index(dataStr, `="`)
	end := strings.Index(dataStr, `";`)
	if start == -1 || end == -1 || end <= start {
		return nil, fmt.Errorf("无效的响应数据: %q", strings.TrimSpace(dataStr))
	}

	fields := strings.Split(dataStr[start+2:end], "~")
	if len(fields) < 4 {
		return nil, fmt.Errorf("数据格式错误: %q", dataStr[start+2:end])
	}

	// 第4个字段(fields[3])为当前价格，A股与港股一致
	currentPrice, err := strconv.ParseFloat(fields[3], 64)
	if err != nil {
		return nil, fmt.Errorf("解析价格失败: %v", err)
	}

	return &StockData{
		Name:  fields[1],
		Price: currentPrice,
		Time:  time.Now().Format("2006-01-02 15:04:05"),
	}, nil
}

// CheckAlerts 检查所有股票提醒
func (sm *StockMonitor) CheckAlerts() string {
	log.Printf("\n📊 %s 检查股票价格...\n", time.Now().Format("15:04:05"))
	var msgs string
	for stockCode, stockInfo := range sm.stocks {
		stockData, err := sm.GetStockPrice(stockCode)
		if err != nil {
			msg := fmt.Sprintf("❌ 获取 %s(%s) 价格失败: %v", stockInfo.Name, stockCode, err)
			log.Println(msg)
			msgs += msg + "\n"
			continue
		}
		stockData.Name = stockInfo.Name
		log.Printf("   %s(%s): %.2f元\n", stockData.Name, stockCode, stockData.Price)

		// 检查是否达到提醒条件
		if stockData.Price <= stockInfo.AlertPrice {
			msgs += sm.sendAlert(stockData, stockCode, stockInfo.AlertPrice, stockInfo.BuyReason) + "\n\n"
		}

		// 避免请求过于频繁
		time.Sleep(1 * time.Second)
	}
	return msgs
}

// sendAlert 发送提醒
func (sm *StockMonitor) sendAlert(stockData *StockData, stockCode string, alertPrice float64, buyReason string) string {
	reasonBlock := ""
	if buyReason != "" {
		reasonBlock = fmt.Sprintf("\n\n📝 买入理由: %s", buyReason)
	}

	msg := fmt.Sprintf(
		"🚨%s🚨\n\n🚨 股票价格提醒!\n\n🚨 股票: %s(%s)\n\n🚨 当前价格: %.2f元\n\n🚨 已低于设定价格: %.2f元%s\n\n🚨 时间: %s\n\n🚨%s🚨",
		strings.Repeat("=", 50),
		stockData.Name, stockCode,
		stockData.Price,
		alertPrice,
		reasonBlock,
		stockData.Time,
		strings.Repeat("=", 50),
	)

	// 同时打印到控制台
	log.Println(msg)

	return msg
}

// StartMonitoring 开始监控
func (sm *StockMonitor) StartMonitoring(interval time.Duration) {
	fmt.Printf("🎯 开始监控股票价格，检查间隔: %v\n", interval)
	fmt.Println("按 Ctrl+C 停止监控")

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for range ticker.C {
		sm.CheckAlerts()
	}
}

func main() {
	// 创建股票监控器
	monitor := NewStockMonitor()

	// 添加要监控的股票
	// 参数：股票代码, 提醒价格, 股票名称
	monitor.AddStockAlert("000001", 100.5, "平安银行")
	monitor.AddStockAlert("513050", 111, "中概互联网")
	monitor.AddStockAlert("600036", 300.0, "招商银行")
	monitor.AddStockAlert("000858", 150.0, "五粮液")
	monitor.AddStockAlert("600519", 16000.0, "贵州茅台")

	// 开始监控，每30秒检查一次
	monitor.StartMonitoring(2 * time.Second)
}
