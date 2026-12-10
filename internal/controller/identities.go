package controller

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"LawQuery/internal/dao/workspace"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

const identityCookie = "lawquery_identity"

type identity struct {
	UserID  int64
	CSRF    string
	Expires time.Time
	Visitor string `json:"-"`
}

type identities struct {
	db     *sql.DB
	redis  *redis.Client
	secure bool
}

func newIdentities(db *sql.DB, client *redis.Client, secure bool) *identities {
	return &identities{db: db, redis: client, secure: secure}
}

func (a *identities) register(router *gin.Engine) {
	routes := router.Group("/api/v1/auth")
	routes.GET("/session", a.session)
	routes.POST("/register", checkSameOrigin(), a.credentials(true))
	routes.POST("/login", checkSameOrigin(), a.credentials(false))
	routes.POST("/logout", checkSameOrigin(), a.logout)
}

func (a *identities) resolve(c *gin.Context, create bool) (identity, status.Code) {
	var who identity
	ctx := c.Request.Context()
	token, _ := c.Cookie(identityCookie)
	if len(token) == 32 {
		key := "lawquery:identity:" + token
		raw, err := a.redis.Get(ctx, key).Bytes()
		if err == nil {
			if json.Unmarshal(raw, &who) != nil {
				return identity{}, status.Unavailable
			}
			remaining := time.Until(who.Expires)
			if remaining > 0 {
				if who.UserID == 0 {
					active, err := a.redis.PExpire(ctx, key, min(remaining, 30*time.Minute)).Result()
					if err != nil {
						return identity{}, status.Unavailable
					}
					if !active {
						return identity{}, status.Forbidden
					}
				}
				who.Visitor = token
				return who, status.OK
			}
		} else if !errors.Is(err, redis.Nil) {
			return identity{}, status.Unavailable
		}
	}
	if !create {
		return identity{}, status.Forbidden
	}
	return a.issue(c, 0)
}

func (a *identities) issue(c *gin.Context, userID int64) (identity, status.Code) {
	duration, ttl := 2*time.Hour, 30*time.Minute
	if userID != 0 {
		duration, ttl = 24*time.Hour, 24*time.Hour
	}
	who := identity{
		UserID: userID, CSRF: workspace.ID(),
		Expires: time.Now().Add(duration), Visitor: workspace.ID(),
	}
	raw, err := json.Marshal(who)
	if err != nil {
		return identity{}, status.InternalError
	}
	if err := a.redis.Set(c.Request.Context(), "lawquery:identity:"+who.Visitor, raw, ttl).Err(); err != nil {
		return identity{}, status.Unavailable
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(identityCookie, who.Visitor, int(duration/time.Second), "/", "", a.secure, true)
	return who, status.OK
}

func (a *identities) replaceVisitor(c *gin.Context, who identity) (identity, status.Code) {
	if err := a.redis.Del(c.Request.Context(), "lawquery:identity:"+who.Visitor).Err(); err != nil {
		return identity{}, status.Unavailable
	}
	return a.issue(c, 0)
}

func (a *identities) canWrite(c *gin.Context, who identity) bool {
	return who.CSRF != "" && subtle.ConstantTimeCompare([]byte(c.GetHeader("X-CSRF-Token")), []byte(who.CSRF)) == 1
}

func identityReply(c *gin.Context, who identity, code status.Code) {
	if code != status.OK {
		respond(c, code, nil)
		return
	}
	mode := "visitor"
	if who.UserID != 0 {
		mode = "account"
	}
	respond(c, status.OK, gin.H{"mode": mode, "csrf_token": who.CSRF, "expires_at": who.Expires})
}

func (a *identities) session(c *gin.Context) {
	who, code := a.resolve(c, true)
	identityReply(c, who, code)
}

func (a *identities) logout(c *gin.Context) {
	who, code := a.resolve(c, false)
	if code != status.OK {
		respond(c, code, nil)
		return
	}
	if !a.canWrite(c, who) {
		respond(c, status.Forbidden, nil)
		return
	}
	next, code := a.replaceVisitor(c, who)
	identityReply(c, next, code)
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]{3,80}$`)

func (a *identities) credentials(register bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		who, code := a.resolve(c, false)
		if code != status.OK {
			respond(c, code, nil)
			return
		}
		if !a.canWrite(c, who) {
			respond(c, status.Forbidden, nil)
			return
		}
		var input struct {
			Username string
			Password string
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2048)
		if c.ShouldBindJSON(&input) != nil || !usernamePattern.MatchString(input.Username) ||
			len(input.Password) < 8 || len(input.Password) > 72 {
			respond(c, status.BadRequest, nil)
			return
		}
		ctx := c.Request.Context()
		username := strings.ToLower(input.Username)
		for _, bucket := range []string{"source:" + c.ClientIP(), "account:" + username} {
			count, err := a.redis.Eval(ctx, `
local count = redis.call('INCR', KEYS[1])
if count == 1 then redis.call('EXPIRE', KEYS[1], 60) end
return count
`, []string{"lawquery:auth:" + bucket}).Int()
			if err != nil {
				respond(c, status.Unavailable, nil)
				return
			}
			if count > 12 {
				limit(c)
				return
			}
		}
		if register {
			hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
			if err == nil {
				_, err = a.db.ExecContext(ctx,
					"INSERT INTO users (username, username_key, password_hash) VALUES (?, ?, ?)",
					input.Username, username, string(hash),
				)
			}
			var duplicate *mysql.MySQLError
			switch {
			case err == nil:
				respond(c, status.Created, nil)
			case errors.As(err, &duplicate) && duplicate.Number == 1062:
				respond(c, status.BadRequest, nil)
			default:
				respond(c, status.Unavailable, nil)
			}
			return
		}
		var user int64
		var hash string
		err := a.db.QueryRowContext(ctx,
			"SELECT id, password_hash FROM users WHERE username_key = ?", username,
		).Scan(&user, &hash)
		if errors.Is(err, sql.ErrNoRows) {
			hash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
		} else if err != nil {
			respond(c, status.Unavailable, nil)
			return
		}
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) != nil || user == 0 {
			respond(c, status.Forbidden, nil)
			return
		}
		if err := a.redis.Del(ctx, "lawquery:identity:"+who.Visitor).Err(); err != nil {
			respond(c, status.Unavailable, nil)
			return
		}
		next, code := a.issue(c, user)
		identityReply(c, next, code)
	}
}
