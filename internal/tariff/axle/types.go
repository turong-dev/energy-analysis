package axle

// MoneyResponse is an amount in minor units of currency.
type MoneyResponse struct {
	AmountMinorUnits int    `json:"amount_minor_units"`
	Currency         string `json:"currency"`
}

// BalanceInfoResponse is the Axle rewards balance for a site.
type BalanceInfoResponse struct {
	CurrentBalance                  MoneyResponse `json:"current_balance"`
	TotalEarnings                   MoneyResponse `json:"total_earnings"`
	MinimumWithdrawalThreshold      MoneyResponse `json:"minimum_withdrawal_threshold"`
	CurrentBalancePence             int           `json:"current_balance_pence"`
	TotalEarningsPence              int           `json:"total_earnings_pence"`
	MinimumWithdrawalThresholdPence int           `json:"minimum_withdrawal_threshold_pence"`
	WithdrawalMinWaitDays           int           `json:"withdrawal_min_wait_days"`
	CanWithdraw                     bool          `json:"can_withdraw"`
	IsBelowWithdrawalMinimum        bool          `json:"is_below_withdrawal_minimum"`
	DaysUntilMinimumWaitTimeMet     int           `json:"days_until_minimum_wait_time_met"`
}

// TransactionDatumResponse is a single Axle VPP reward transaction.
type TransactionDatumResponse struct {
	TransactionType string  `json:"transaction_type"`
	TransactionID   string  `json:"transaction_id"`
	StartTime       string  `json:"start_time"`
	EndTime         string  `json:"end_time"`
	SettlementDate  string  `json:"settlement_date"`
	CreditPence     int     `json:"credit_pence"`
	FlexKWh         float64 `json:"flex_kwh"`
}

// TransactionDataResponse is the Axle reward transaction history for a site.
type TransactionDataResponse struct {
	SiteID                      string                     `json:"site_id"`
	Transactions                []TransactionDatumResponse `json:"transactions"`
	IsBelowWithdrawalMinimum    bool                       `json:"is_below_withdrawal_minimum"`
	DaysUntilMinimumWaitTimeMet int                        `json:"days_until_minimum_wait_time_met"`
}

// AuthResponse is returned by the Axle token endpoint.
type AuthResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

// HomeAssistantEvent is the next grid event from the Axle Home Assistant endpoint.
type HomeAssistantEvent struct {
	StartTime    string `json:"start_time"`
	EndTime      string `json:"end_time"`
	ImportExport string `json:"import_export"`
	UpdatedAt    string `json:"updated_at"`
}
