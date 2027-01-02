package inventory

import "github.com/whynpc9/dbark/internal/catalog"

const environmentSQL = `
SELECT CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')), DB_NAME(), CONVERT(nvarchar(128),SERVERPROPERTY('ProductVersion')),
    CONVERT(int,SERVERPROPERTY('ProductMajorVersion')), COALESCE(HAS_PERMS_BY_NAME(DB_NAME(),'DATABASE','VIEW DEFINITION'),0),
    CASE WHEN EXISTS (SELECT 1 FROM sys.database_permissions p JOIN sys.user_token u ON u.principal_id=p.grantee_principal_id
        WHERE p.state='D' AND p.class IN (0,1,3,6) AND p.permission_name='VIEW DEFINITION') THEN 1 ELSE 0 END,
    d.compatibility_level, CONVERT(nvarchar(128),d.collation_name), d.is_recursive_triggers_on, d.is_read_committed_snapshot_on,
    CONVERT(bit,(SELECT CONVERT(int,value_in_use) FROM sys.configurations WHERE name='nested triggers'))
FROM sys.databases d WHERE d.database_id=DB_ID()`

// The kinds match internal/catalog, so that both derive the same stable id.
const namesSQL = `
SELECT o.object_id,s.name,o.name,COALESCE(parent.name,N''),
    CASE o.type WHEN 'U' THEN 'table' WHEN 'V' THEN 'view' WHEN 'SO' THEN 'sequence' ELSE LOWER(RTRIM(o.type_desc)) END
FROM sys.objects o JOIN sys.schemas s ON s.schema_id=o.schema_id LEFT JOIN sys.objects parent ON parent.object_id=o.parent_object_id
WHERE o.is_ms_shipped=0 AND o.type NOT IN ('PK','TT','D','F','UQ','C','IT','S','SQ')
UNION ALL
SELECT 0,s.name,t.name,N'',CASE WHEN t.is_table_type=1 THEN 'table_type' ELSE 'user_type' END
FROM sys.types t JOIN sys.schemas s ON s.schema_id=t.schema_id WHERE t.is_user_defined=1`

// DDL triggers belong to the database and are missing from sys.objects.
const modulesSQL = `
SELECT o.object_id,s.name,o.name,COALESCE(parent.name,N''),RTRIM(o.type),LOWER(RTRIM(o.type_desc)),
    COALESCE(OBJECTPROPERTYEX(o.object_id,'IsEncrypted'),0),
    (SELECT COUNT(*) FROM sys.numbered_procedures n WHERE n.object_id=o.object_id),
    m.definition,m.uses_ansi_nulls,m.uses_quoted_identifier,m.is_schema_bound,m.null_on_null_input,m.uses_native_compilation,
    CASE WHEN m.execute_as_principal_id IS NULL THEN N'caller' WHEN m.execute_as_principal_id=-2 THEN N'owner'
        ELSE COALESCE(N'principal:'+USER_NAME(m.execute_as_principal_id),N'unknown') END,
    CONVERT(bit,OBJECTPROPERTYEX(o.object_id,'IsDeterministic')),CONVERT(bit,OBJECTPROPERTYEX(o.object_id,'SystemDataAccess')),
    CONVERT(bit,OBJECTPROPERTYEX(o.object_id,'UserDataAccess')),COALESCE(y.base_object_name,N'')
FROM sys.objects o JOIN sys.schemas s ON s.schema_id=o.schema_id LEFT JOIN sys.objects parent ON parent.object_id=o.parent_object_id
LEFT JOIN sys.sql_modules m ON m.object_id=o.object_id LEFT JOIN sys.synonyms y ON y.object_id=o.object_id
WHERE o.is_ms_shipped=0 AND o.type IN ('P','FN','TF','IF','TR','SN','PC','FS','FT','TA','AF','X')
UNION ALL
SELECT t.object_id,N'',t.name,N'','DT','ddl_trigger',COALESCE(OBJECTPROPERTYEX(t.object_id,'IsEncrypted'),CASE WHEN m.definition IS NULL THEN 1 ELSE 0 END),0,
    m.definition,m.uses_ansi_nulls,m.uses_quoted_identifier,m.is_schema_bound,m.null_on_null_input,m.uses_native_compilation,
    CASE WHEN m.execute_as_principal_id IS NULL THEN N'caller' WHEN m.execute_as_principal_id=-2 THEN N'owner'
        ELSE COALESCE(N'principal:'+USER_NAME(m.execute_as_principal_id),N'unknown') END,NULL,NULL,NULL,N''
FROM sys.triggers t LEFT JOIN sys.sql_modules m ON m.object_id=t.object_id WHERE t.parent_class=0 AND t.is_ms_shipped=0`

const parametersSQL = `
SELECT p.object_id,p.parameter_id,p.name,COALESCE(b.name,t.name,N'<unknown>'),
    CASE WHEN t.is_user_defined=1 THEN QUOTENAME(SCHEMA_NAME(t.schema_id))+N'.'+QUOTENAME(t.name) ELSE N'' END,
    p.max_length,p.precision,p.scale,CONVERT(bit,COALESCE(p.is_nullable,1)),p.is_output,p.is_readonly,CONVERT(bit,COALESCE(t.is_table_type,0)),
    p.is_cursor_ref,p.has_default_value
FROM sys.parameters p LEFT JOIN sys.types t ON t.user_type_id=p.user_type_id
LEFT JOIN sys.types b ON b.user_type_id=p.system_type_id AND b.is_user_defined=0
ORDER BY p.object_id,p.parameter_id`

const resultColumnsSQL = `
SELECT c.object_id,c.column_id,c.name,COALESCE(b.name,t.name,N'<unknown>'),
    CASE WHEN t.is_user_defined=1 THEN QUOTENAME(SCHEMA_NAME(t.schema_id))+N'.'+QUOTENAME(t.name) ELSE N'' END,
    c.max_length,c.precision,c.scale,c.is_nullable
FROM sys.columns c JOIN sys.objects o ON o.object_id=c.object_id LEFT JOIN sys.types t ON t.user_type_id=c.user_type_id
LEFT JOIN sys.types b ON b.user_type_id=c.system_type_id AND b.is_user_defined=0
WHERE o.type IN ('TF','IF','FT') ORDER BY c.object_id,c.column_id`

const triggersSQL = `
SELECT t.object_id,t.parent_id,t.is_disabled,t.is_instead_of_trigger,t.is_not_for_replication,e.type_desc,
    CONVERT(bit,COALESCE(te.is_first,0)),CONVERT(bit,COALESCE(te.is_last,0))
FROM sys.triggers t JOIN sys.trigger_events te ON te.object_id=t.object_id
CROSS APPLY (SELECT te.type_desc COLLATE DATABASE_DEFAULT) e(type_desc)
WHERE t.is_ms_shipped=0`

const dependenciesSQL = `
SELECT DISTINCT d.referencing_id,LOWER(d.referenced_class_desc),COALESCE(d.referenced_server_name,N''),COALESCE(d.referenced_database_name,N''),
    COALESCE(d.referenced_schema_name,N''),d.referenced_entity_name,COALESCE(d.referenced_id,0),d.is_caller_dependent,d.is_ambiguous, ` + catalog.SQLServerTransitionCase + `
FROM sys.sql_expression_dependencies d WHERE d.referencing_class IN (1,12) AND d.referenced_entity_name IS NOT NULL`

const jobAccessSQL = `
SELECT CASE WHEN HAS_PERMS_BY_NAME('msdb.dbo.sysjobs','OBJECT','SELECT')=1 AND HAS_PERMS_BY_NAME('msdb.dbo.sysjobsteps','OBJECT','SELECT')=1 THEN 1 ELSE 0 END`

const jobsSQL = `
SELECT j.name,CONVERT(bit,j.enabled),s.step_id,s.subsystem,COALESCE(s.command,N'')
FROM msdb.dbo.sysjobs j JOIN msdb.dbo.sysjobsteps s ON s.job_id=j.job_id
WHERE s.database_name=DB_NAME() ORDER BY j.name,s.step_id`
