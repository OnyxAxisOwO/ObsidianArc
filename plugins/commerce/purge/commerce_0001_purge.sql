-- Undo schema for the commerce plugin when uninstalled with data removal.

DROP INDEX IF EXISTS idx_commerce_commissions_inviter;
DROP INDEX IF EXISTS idx_commerce_orders_status;
DROP INDEX IF EXISTS idx_commerce_orders_user;

DROP TABLE IF EXISTS commerce_commissions;
DROP TABLE IF EXISTS commerce_coupon_redemptions;
DROP TABLE IF EXISTS commerce_coupons;
DROP TABLE IF EXISTS commerce_orders;
DROP TABLE IF EXISTS commerce_plans;
