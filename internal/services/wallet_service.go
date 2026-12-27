package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/dto"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/models"
	"github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ/internal/repo"
	"github.com/google/uuid"
)

// DebitWallet deducts currency from the player's wallet with atomic validation.
func DebitWallet(ctx context.Context, clientID int, req *dto.WalletDebitRequestDTO) (*dto.WalletTransactionDTO, int, error) {
	if err := req.Validate(); err != nil {
		return nil, http.StatusBadRequest, err
	}

	entry, balanceAfter, err := repo.DebitWalletBalance(ctx, clientID, req.Currency, req.Amount, req.Reason, req.ReferenceID)
	if err != nil {
		if errors.Is(err, repo.ErrInsufficientFunds) {
			return nil, http.StatusBadRequest, fmt.Errorf("not enough %s", req.Currency)
		}
		if errors.Is(err, repo.ErrProfileNotFound) {
			// Ensure profile exists then retry once
			if _, pErr := GetOrCreateProfile(ctx, clientID); pErr == nil {
				entry, balanceAfter, err = repo.DebitWalletBalance(ctx, clientID, req.Currency, req.Amount, req.Reason, req.ReferenceID)
			}
		}
		if err != nil {
			if errors.Is(err, repo.ErrInsufficientFunds) {
				return nil, http.StatusBadRequest, fmt.Errorf("not enough %s", req.Currency)
			}
			return nil, http.StatusInternalServerError, fmt.Errorf("failed to process debit: %w", err)
		}
	}

	res := &dto.WalletTransactionDTO{
		ID:           entry.ID,
		UserID:       strconv.Itoa(clientID),
		Currency:     entry.Currency,
		Direction:    entry.Direction,
		Amount:       entry.Amount,
		Reason:       req.Reason,
		BalanceAfter: balanceAfter,
		CreatedAt:    entry.CreatedAt,
	}

	return res, http.StatusOK, nil
}

// CreditWallet adds an in-game reward the app reports (spin wheel, chests).
// Only the reasons in dto.ClientRewardRules are accepted, each with a per-credit
// and a daily ceiling. Real-money purchases never come through here.
func CreditWallet(ctx context.Context, clientID int, req *dto.WalletCreditRequestDTO) (*dto.WalletTransactionDTO, int, error) {
	rule, err := req.Validate()
	if err != nil {
		return nil, http.StatusBadRequest, err
	}

	credit := func() (*models.WalletLedger, int, error) {
		return repo.CreditWalletBalance(ctx, clientID, req.Currency, req.Amount, req.Reason, req.ReferenceID, rule.MaxPerDay)
	}
	entry, balanceAfter, err := credit()
	if errors.Is(err, repo.ErrProfileNotFound) {
		if _, pErr := GetOrCreateProfile(ctx, clientID); pErr == nil {
			entry, balanceAfter, err = credit()
		}
	}
	if err != nil {
		if errors.Is(err, repo.ErrDailyRewardLimit) {
			return nil, http.StatusTooManyRequests, fmt.Errorf("daily limit reached for %s", req.Reason)
		}
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to process credit: %w", err)
	}

	res := &dto.WalletTransactionDTO{
		ID:           entry.ID,
		UserID:       strconv.Itoa(clientID),
		Currency:     entry.Currency,
		Direction:    entry.Direction,
		Amount:       entry.Amount,
		Reason:       req.Reason,
		BalanceAfter: balanceAfter,
		CreatedAt:    entry.CreatedAt,
	}

	return res, http.StatusOK, nil
}

// GetWalletBalance returns current coins and gems for a client.
func GetWalletBalance(ctx context.Context, clientID int) (*dto.WalletBalanceDTO, int, error) {
	coins, gems, err := repo.GetWalletBalance(ctx, clientID)
	if err != nil {
		if errors.Is(err, repo.ErrProfileNotFound) {
			p, pErr := GetOrCreateProfile(ctx, clientID)
			if pErr != nil {
				return nil, http.StatusInternalServerError, fmt.Errorf("failed to initialize profile: %w", pErr)
			}
			return &dto.WalletBalanceDTO{Coins: p.Coins, Gems: p.Gems}, http.StatusOK, nil
		}
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to fetch wallet balance: %w", err)
	}

	return &dto.WalletBalanceDTO{
		Coins: coins,
		Gems:  gems,
	}, http.StatusOK, nil
}

// GetWalletTransactions returns a page of a player's transactions. With a cursor
// (next_cursor of the previous page) the offset is ignored.
func GetWalletTransactions(ctx context.Context, clientID int, limit, offset int, cursor string) (*dto.WalletHistoryResponseDTO, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	var (
		entries []models.WalletLedger
		total   *int64
		err     error
	)
	if cursor != "" {
		at, id, cErr := parseLedgerCursor(cursor)
		if cErr != nil {
			return nil, http.StatusBadRequest, cErr
		}
		offset = 0
		entries, err = repo.GetWalletLedgerBefore(ctx, clientID, limit, at, id)
	} else {
		var n int64
		entries, n, err = repo.GetWalletLedgerHistory(ctx, clientID, limit, offset)
		total = &n
	}
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to fetch transactions: %w", err)
	}

	dtos := make([]dto.WalletTransactionDTO, 0, len(entries))
	for _, e := range entries {
		dtos = append(dtos, dto.WalletTransactionDTO{
			ID:           e.ID,
			UserID:       strconv.Itoa(clientID),
			Currency:     e.Currency,
			Direction:    e.Direction,
			Amount:       e.Amount,
			Reason:       e.TransactionType,
			BalanceAfter: e.BalanceAfter,
			CreatedAt:    e.CreatedAt,
		})
	}

	return &dto.WalletHistoryResponseDTO{
		Transactions: dtos,
		Total:        total,
		Limit:        limit,
		Offset:       offset,
		NextCursor:   nextLedgerCursor(entries, limit),
	}, http.StatusOK, nil
}

// nextLedgerCursor points after the last entry, or is empty when the page is not full.
func nextLedgerCursor(entries []models.WalletLedger, limit int) string {
	if len(entries) < limit {
		return ""
	}
	last := entries[len(entries)-1]
	return fmt.Sprintf("%d_%s", last.CreatedAt.UnixMicro(), last.ID)
}

func parseLedgerCursor(cursor string) (time.Time, string, error) {
	micros, id, ok := strings.Cut(cursor, "_")
	at, err := strconv.ParseInt(micros, 10, 64)
	if !ok || err != nil || uuid.Validate(id) != nil {
		return time.Time{}, "", errors.New("invalid cursor")
	}
	return time.UnixMicro(at).UTC(), id, nil
}
