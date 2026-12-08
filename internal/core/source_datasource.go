package core

import (
	"context"
	"errors"

	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type sourceErrorWrap struct {
	message string
	err     error
}

func (e *sourceErrorWrap) Error() string {
	return e.message
}

func (e *sourceErrorWrap) Unwrap() error {
	return e.err
}

func normalizeDatasourceError(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, models.ErrNotFound) {
		return ErrSourceNotFound
	}

	if validationErr, ok := errors.AsType[*datasource.ValidationError](err); ok {
		return &ValidationError{
			Field:   validationErr.Field,
			Message: validationErr.AdminMessage(),
			Err:     validationErr.Err,
		}
	}

	if errors.Is(err, datasource.ErrSourceAlreadyExists) {
		return &sourceErrorWrap{
			message: err.Error(),
			err:     ErrSourceAlreadyExists,
		}
	}

	return err
}

// CreateSourceFromRequest creates a source. record, when set, runs last in
// the transaction that stores it.
func CreateSourceFromRequest(ctx context.Context, ds *datasource.Service, req *models.CreateSourceRequest, record func(tx store.StoreOps, created *models.Source) error) (*models.Source, error) {
	source, err := ds.CreateSource(ctx, req, record)
	if err != nil {
		return nil, normalizeDatasourceError(err)
	}
	return source, nil
}

func ValidateSourceConnection(ctx context.Context, ds *datasource.Service, req *models.ValidateConnectionRequest) (*models.ConnectionValidationResult, error) {
	result, err := ds.ValidateConnection(ctx, req)
	if err != nil {
		return nil, normalizeDatasourceError(err)
	}
	return result, nil
}
