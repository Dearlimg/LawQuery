package migrations

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"LawQuery/internal/config"
	"github.com/go-sql-driver/mysql"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	mysqlmigrate "github.com/golang-migrate/migrate/v4/database/mysql"
	pgmigrate "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed mysql/*.sql postgres/*.sql
var files embed.FS

func Up(cfg config.Databases) error {
	if err := MySQLUp(cfg); err != nil {
		return err
	}

	return up("postgres", "pgx", cfg.PostgresURL(), func(db *sql.DB) (database.Driver, error) {
		return pgmigrate.WithInstance(db, &pgmigrate.Config{DatabaseName: cfg.Postgres.Name})
	})
}

func MySQLUp(cfg config.Databases) error {
	return up("mysql", "mysql", cfg.MySQLDSN(true), func(db *sql.DB) (database.Driver, error) {
		return mysqlmigrate.WithInstance(db, &mysqlmigrate.Config{DatabaseName: cfg.MySQL.Name})
	})
}

func up(directory, sqlDriver, dsn string, open func(*sql.DB) (database.Driver, error)) error {
	source, err := iofs.New(files, directory)
	if err != nil {
		return fmt.Errorf("%s migration files: %w", directory, err)
	}
	db, err := sql.Open(sqlDriver, dsn)
	if err != nil {
		return config.DatabaseError(directory+" connection", err)
	}
	defer db.Close()
	driver, err := open(db)
	if err != nil {
		return safeMigrationError(directory+" migration setup", err)
	}
	defer driver.Close()
	migrator, err := migrate.NewWithInstance("iofs", source, directory, driver)
	if err != nil {
		return fmt.Errorf("%s initialize migration: %w", directory, err)
	}
	defer source.Close()

	err = migrator.Up()
	if errors.Is(err, migrate.ErrNoChange) {
		return nil
	}
	var dirty migrate.ErrDirty
	if errors.As(err, &dirty) {
		return fmt.Errorf("%s migration is dirty at version %d", directory, dirty.Version)
	}
	if err != nil {
		version, isDirty, versionErr := migrator.Version()
		if versionErr == nil && isDirty {
			return safeMigrationError(fmt.Sprintf("%s migrate up at version %d (dirty)", directory, version), err)
		}
		return safeMigrationError(directory+" migrate up", err)
	}
	return nil
}

func safeMigrationError(operation string, err error) error {
	var migrationErr database.Error
	if errors.As(err, &migrationErr) && migrationErr.OrigErr != nil {
		err = migrationErr.OrigErr
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return fmt.Errorf("%s: MySQL error %d", operation, mysqlErr.Number)
	}
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return fmt.Errorf("%s: PostgreSQL SQLSTATE %s", operation, pgErr.SQLState())
	}
	if err == migrate.ErrLockTimeout {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return config.DatabaseError(operation, err)
}

func Check(db *sql.DB) func(context.Context) error {
	return checkVersion(db, 1)
}

func CheckMySQL(db *sql.DB) func(context.Context) error {
	return checkVersion(db, 3)
}

func checkVersion(db *sql.DB, minimum int) func(context.Context) error {
	return func(ctx context.Context) error {
		var version int
		var dirty bool
		err := db.QueryRowContext(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty)
		if err != nil {
			return err
		}
		if version < minimum || dirty {
			return errors.New("required migration is missing or dirty")
		}
		return nil
	}
}
