package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"LawQuery/internal/logic/agent"
	"github.com/go-sql-driver/mysql"
)

type Config struct {
	Databases
	ServerPort    string
	RedisAddr     string
	RedisPassword string
	RedisDB       int
	SecureCookie  bool
}

type Database struct {
	Host     string
	Port     string
	Name     string
	User     string
	Password string
}

type Databases struct {
	MySQL           Database
	Postgres        Database
	PostgresSSLMode string
}

type DeepSeek struct {
	URL     string
	APIKey  string
	Model   string
	Timeout time.Duration
}

func Load() (Config, error) {
	db, err := LoadDatabases()
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Databases:     db,
		ServerPort:    value("SERVER_PORT", "8080"),
		RedisAddr:     value("REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword: os.Getenv("REDIS_PASSWORD"),
	}
	if !validPort(cfg.ServerPort) {
		return Config{}, errors.New("SERVER_PORT must be a TCP port")
	}
	host, port, err := net.SplitHostPort(cfg.RedisAddr)
	if err != nil || host == "" || !validPort(port) {
		return Config{}, errors.New("REDIS_ADDR must contain a host and TCP port")
	}
	cfg.RedisDB, err = strconv.Atoi(value("REDIS_DB", "0"))
	if err != nil || cfg.RedisDB < 0 {
		return Config{}, errors.New("REDIS_DB must be a non-negative integer")
	}
	cfg.SecureCookie, err = strconv.ParseBool(value("SESSION_COOKIE_SECURE", "false"))
	if err != nil {
		return Config{}, errors.New("SESSION_COOKIE_SECURE must be a boolean")
	}
	return cfg, nil
}

func LoadDatabases() (Databases, error) {
	cfg := Databases{
		MySQL:           database("MYSQL", "3306"),
		Postgres:        database("POSTGRES", "5432"),
		PostgresSSLMode: value("POSTGRES_SSLMODE", "disable"),
	}
	if !validPort(cfg.MySQL.Port) || !validPort(cfg.Postgres.Port) {
		return Databases{}, errors.New("MYSQL_PORT and POSTGRES_PORT must be TCP ports")
	}
	switch cfg.PostgresSSLMode {
	case "disable", "require", "verify-ca", "verify-full":
	default:
		return Databases{}, errors.New("invalid POSTGRES_SSLMODE")
	}
	return cfg, nil
}

func LoadDeepSeek() (DeepSeek, error) {
	cfg := DeepSeek{
		URL:    value("DEEPSEEK_URL", "https://api.deepseek.com/chat/completions"),
		APIKey: strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")),
		Model:  value("DEEPSEEK_MODEL", "deepseek-flash"),
	}
	if cfg.APIKey == "" {
		return DeepSeek{}, ErrModelKeyMissing
	}
	endpoint, err := url.Parse(cfg.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil {
		return DeepSeek{}, errors.New("DEEPSEEK_URL must be an HTTPS endpoint without credentials")
	}
	cfg.Timeout, err = loadModelTimeout(agent.DefaultLimits().Timeout)
	if err != nil {
		return DeepSeek{}, err
	}
	return cfg, nil
}

func (d Databases) MySQLDSN(migrate bool) string {
	c := mysql.NewConfig()
	c.User, c.Passwd, c.DBName = d.MySQL.User, d.MySQL.Password, d.MySQL.Name
	c.Net, c.Addr = "tcp", net.JoinHostPort(d.MySQL.Host, d.MySQL.Port)
	c.Timeout, c.ReadTimeout, c.WriteTimeout = 3*time.Second, 30*time.Second, 30*time.Second
	c.ParseTime, c.MultiStatements = true, migrate
	c.Params = map[string]string{"charset": "utf8mb4", "time_zone": "'+00:00'"}
	return c.FormatDSN()
}

func (d Databases) PostgresURL() string {
	u := url.URL{
		Scheme:  "postgres",
		User:    url.UserPassword(d.Postgres.User, d.Postgres.Password),
		Host:    net.JoinHostPort(d.Postgres.Host, d.Postgres.Port),
		Path:    "/" + d.Postgres.Name,
		RawPath: "/" + url.PathEscape(d.Postgres.Name),
	}
	q := url.Values{"sslmode": {d.PostgresSSLMode}, "timezone": {"UTC"}, "connect_timeout": {"3"}}
	u.RawQuery = q.Encode()
	return u.String()
}

func database(prefix, defaultPort string) Database {
	return Database{
		Host:     value(prefix+"_HOST", "127.0.0.1"),
		Port:     value(prefix+"_PORT", defaultPort),
		Name:     value(prefix+"_DATABASE", "lawquery"),
		User:     value(prefix+"_USER", "lawquery"),
		Password: os.Getenv(prefix + "_PASSWORD"),
	}
}

func value(name, fallback string) string {
	if result := strings.TrimSpace(os.Getenv(name)); result != "" {
		return result
	}
	return fallback
}

func validPort(value string) bool {
	port, err := strconv.ParseUint(value, 10, 16)
	return err == nil && port > 0
}

func DatabaseError(name string, err error) error {
	// Driver errors can include the configured URI or authentication details.
	return fmt.Errorf("%s: %T", name, err)
}
